package songs

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
)

const Unwanted = math.MaxInt

var (
	ErrNoRoom  = errors.New("not enough room for this song")
	ErrInvalid = errors.New("the song has an invalid ID or file type")

	validID  = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	validExt = regexp.MustCompile(`^[a-z0-9]{1,10}$`)
)

type Song struct {
	maple.Track
	File string    `json:"file"`
	Size int64     `json:"size"`
	Used time.Time `json:"used"`
}

type Store struct {
	folder string
	limit  int64

	mu       sync.Mutex
	songs    map[string]*Song
	reserved int64
	users    map[any]map[string]int
}

func Open(folder string, limit int64) (*Store, error) {
	s := &Store{folder: folder, limit: limit, songs: map[string]*Song{}, users: map[any]map[string]int{}}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(s.index())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var saved []*Song
	if err == nil && json.Unmarshal(data, &saved) != nil {
		slog.Warn("the song list was damaged, so songs will be fetched again")
	}
	for _, song := range saved {
		info, err := os.Stat(s.Path(*song))
		if err == nil && validID.MatchString(song.ID) && info.Size() == song.Size && song.File == filepath.Base(song.File) {
			s.songs[song.ID] = song
		}
	}
	return s, s.tidy()
}

func (s *Store) index() string {
	return filepath.Join(s.folder, "songs.json")
}

func (s *Store) tidy() error {
	known := map[string]bool{filepath.Base(s.index()): true}
	for _, song := range s.songs {
		known[song.File] = true
	}
	entries, err := os.ReadDir(s.folder)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		ours := strings.HasPrefix(name, ".partial-") || validID.MatchString(strings.TrimSuffix(name, filepath.Ext(name)))
		if !entry.IsDir() && ours && !known[name] {
			if err := os.Remove(filepath.Join(s.folder, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) Path(song Song) string {
	return filepath.Join(s.folder, song.File)
}

func (s *Store) Get(id string) (Song, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	song := s.songs[id]
	if song == nil {
		return Song{}, false
	}
	return *song, true
}

func (s *Store) List() []Song {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]Song, 0, len(s.songs))
	for _, song := range s.songs {
		list = append(list, *song)
	}
	return list
}

func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.songs)
}

func (s *Store) Use(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if song := s.songs[id]; song != nil {
		song.Used = time.Now()
		s.save()
	}
}

func (s *Store) Keep(user any, ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ranks := make(map[string]int, len(ids))
	for rank, id := range ids {
		if _, ok := ranks[id]; !ok {
			ranks[id] = rank
		}
	}
	s.users[user] = ranks
}

func (s *Store) Rank(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rank(id)
}

func (s *Store) rank(id string) int {
	best := Unwanted
	for _, ranks := range s.users {
		if rank, ok := ranks[id]; ok {
			best = min(best, rank)
		}
	}
	return best
}

func (s *Store) used() int64 {
	total := s.reserved
	for _, song := range s.songs {
		total += song.Size
	}
	return total
}

type Slot struct {
	*os.File
	store *Store
	size  int64
	done  bool
}

func (s *Store) Reserve(size int64, rank int) (*Slot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if size <= 0 || !s.makeRoom(size, rank) {
		return nil, ErrNoRoom
	}
	file, err := os.CreateTemp(s.folder, ".partial-*")
	if err != nil {
		return nil, err
	}
	s.reserved += size
	return &Slot{File: file, store: s, size: size}, nil
}

func (s *Store) makeRoom(size int64, rank int) bool {
	need := s.used() + size - s.limit
	if need <= 0 {
		return true
	}
	var old []*Song
	for _, song := range s.songs {
		if held := s.rank(song.ID); held == Unwanted || held > rank {
			old = append(old, song)
		}
	}
	slices.SortFunc(old, func(a, b *Song) int {
		return cmp.Or(cmp.Compare(s.rank(b.ID), s.rank(a.ID)), a.Used.Compare(b.Used))
	})
	var remove []*Song
	for _, song := range old {
		if need <= 0 {
			break
		}
		remove = append(remove, song)
		need -= song.Size
	}
	if need > 0 {
		return false
	}
	for _, song := range remove {
		if err := os.Remove(s.Path(*song)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("couldn't remove an old song", "title", song.Title, "error", err)
			return false
		}
		slog.Info("removed an old song", "title", song.Title)
		delete(s.songs, song.ID)
	}
	s.save()
	return true
}

func (s *Store) save() {
	list := make([]*Song, 0, len(s.songs))
	for _, song := range s.songs {
		list = append(list, song)
	}
	data, err := json.Marshal(list)
	if err == nil {
		err = maple.WriteFile(s.index(), data)
	}
	if err != nil {
		slog.Warn("couldn't save the song list", "error", err)
	}
}

func (slot *Slot) Save(track maple.Track, ext string) error {
	s := slot.store
	if !validID.MatchString(track.ID) || !validExt.MatchString(ext) {
		slot.Discard()
		return ErrInvalid
	}
	err := slot.Sync()
	if closed := slot.Close(); err == nil {
		err = closed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	song := &Song{Track: track, File: strings.ToLower(track.ID) + "." + ext, Size: slot.size, Used: time.Now()}
	if err == nil {
		err = os.Rename(slot.Name(), s.Path(*song))
	}
	if err != nil {
		_ = os.Remove(slot.Name())
	} else {
		if old := s.songs[track.ID]; old != nil && old.File != song.File {
			_ = os.Remove(s.Path(*old))
		}
		s.songs[track.ID] = song
		s.save()
	}
	s.release(slot)
	return err
}

func (slot *Slot) Discard() {
	_ = slot.Close()
	_ = os.Remove(slot.Name())
	slot.store.mu.Lock()
	defer slot.store.mu.Unlock()
	slot.store.release(slot)
}

func (s *Store) release(slot *Slot) {
	if !slot.done {
		slot.done = true
		s.reserved -= slot.size
	}
}
