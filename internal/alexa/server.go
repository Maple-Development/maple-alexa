package alexa

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/covers"
	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/player"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

const (
	maxRequest  = 256 << 10
	audioFor    = 6 * time.Hour
	arriveAfter = 25 * time.Second
	lookEvery   = 200 * time.Millisecond
	startWithin = time.Minute
	coverWithin = 10 * time.Second
	expectFor   = 15 * time.Second
)

//go:embed icon.png
var icon []byte

//go:embed icon-small.png
var smallIcon []byte

type Secret struct {
	Path string `json:"path"`
	Key  []byte `json:"key"`
}

func LoadSecret(file string) (Secret, error) {
	var secret Secret
	data, err := os.ReadFile(file)
	if err == nil && json.Unmarshal(data, &secret) == nil && secret.Path != "" && len(secret.Key) == 32 {
		return secret, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return secret, err
	}
	secret = Secret{Path: strings.ToLower(rand.Text()), Key: make([]byte, 32)}
	_, _ = rand.Read(secret.Key)
	if data, err = json.Marshal(secret); err != nil {
		return secret, err
	}
	return secret, maple.WriteFile(file, data)
}

type expectation struct {
	id string
	at time.Time
}

type Server struct {
	public    string
	secret    Secret
	store     *songs.Store
	converter *Converter
	covers    *covers.Covers
	verifier  *verifier

	mu       sync.RWMutex
	asked    time.Time
	found    bool
	misses   int
	expected []expectation
	players  map[string]Player
}

func NewServer(public string, secret Secret, store *songs.Store, converter *Converter, pictures *covers.Covers) *Server {
	return &Server{
		public:    strings.TrimRight(public, "/"),
		secret:    secret,
		store:     store,
		converter: converter,
		covers:    pictures,
		players:   map[string]Player{},
		verifier:  &verifier{},
	}
}

func (s *Server) Add(id string, speaker Player) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.players[id] = speaker
}

func (s *Server) Remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.players, id)
}

func (s *Server) Has(id string) bool {
	return s.player(id) != nil
}

func (s *Server) player(id string) Player {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.players[id]
}

func (s *Server) note(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = time.Now()
	switch name {
	case searchFor:
		if s.found {
			s.misses++
		}
		s.found = true
	case startPlaying, playNext:
		s.found, s.misses = false, 0
	}
}

func (s *Server) Activity() (last time.Time, misses int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	misses = s.misses
	if s.found && time.Since(s.asked) > startWithin {
		misses++
	}
	return s.asked, misses
}

func (s *Server) Renewed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.found, s.misses = false, 0
}

func (s *Server) Endpoint() string {
	return s.public + "/music/" + s.secret.Path
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /music/{path}", s.music)
	mux.HandleFunc("GET /cover/{track}/{signature}", s.cover)
	mux.HandleFunc("GET /audio/{device}/{key}/{track}/{until}/{signature}", s.audio)
	for path, image := range map[string][]byte{"GET /icon.png": icon, "GET /icon-small.png": smallIcon} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(image)
		})
	}
	return mux
}

func (s *Server) music(w http.ResponseWriter, r *http.Request) {
	if !hmac.Equal([]byte(r.PathValue("path")), []byte(s.secret.Path)) {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil {
		http.Error(w, "That request is too large.", http.StatusRequestEntityTooLarge)
		return
	}
	if err := s.verifier.verify(r.Context(), r.Header, body); err != nil {
		slog.Warn("refused a request that isn't from Alexa", "error", err)
		http.Error(w, "That request isn't from Alexa.", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(s.handle(body)); err != nil {
		slog.Warn("couldn't answer Alexa", "error", err)
	}
}

func (s *Server) sign(parts ...string) string {
	mac := hmac.New(sha256.New, s.secret.Key)
	fmt.Fprint(mac, strings.Join(parts, "/"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) audioAddress(device string, item player.Item) (string, time.Time) {
	until := time.Now().Add(audioFor).Truncate(time.Second)
	parts := []string{device, item.Key, item.Track.ID, strconv.FormatInt(until.Unix(), 10)}
	return s.public + "/audio/" + strings.Join(parts, "/") + "/" + s.sign(parts...) + ".mp3", until
}

func (s *Server) audio(w http.ResponseWriter, r *http.Request) {
	device, key, track, until := r.PathValue("device"), r.PathValue("key"), r.PathValue("track"), r.PathValue("until")
	signature := strings.TrimSuffix(r.PathValue("signature"), ".mp3")
	expires, err := strconv.ParseInt(until, 10, 64)
	if err != nil || !hmac.Equal([]byte(signature), []byte(s.sign(device, key, track, until))) || time.Now().Unix() > expires {
		http.NotFound(w, r)
		return
	}
	song, ok := s.arrival(r.Context(), track)
	if !ok {
		slog.Warn("a song didn't arrive in time", "track", track)
		http.Error(w, "That song isn't here yet.", http.StatusServiceUnavailable)
		return
	}
	stream, err := s.converter.Stream(r.Context(), song, s.store.Path(song))
	if err != nil {
		slog.Warn("couldn't open a song", "title", song.Title, "error", err)
		http.Error(w, "That song can't be played.", http.StatusInternalServerError)
		return
	}
	defer stream.Close()
	slog.Info("sending a song", "title", song.Title, "range", r.Header.Get("Range"))
	if speaker := s.player(device); speaker != nil && r.Method == http.MethodGet {
		s.store.Use(song.ID)
		speaker.Fetched(key)
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	http.ServeContent(w, r, "", time.Time{}, stream)
}

func (s *Server) arrival(ctx context.Context, id string) (songs.Song, bool) {
	ctx, cancel := context.WithTimeout(ctx, arriveAfter)
	defer cancel()
	for {
		if song, ok := s.store.Get(id); ok {
			return song, true
		}
		select {
		case <-ctx.Done():
			return songs.Song{}, false
		case <-time.After(lookEvery):
		}
	}
}

func (s *Server) coverAddress(id string) string {
	return s.public + "/cover/" + id + "/" + s.sign("cover", id) + ".jpg"
}

func (s *Server) cover(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("track")
	if !hmac.Equal([]byte(strings.TrimSuffix(r.PathValue("signature"), ".jpg")), []byte(s.sign("cover", id))) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), coverWithin)
	defer cancel()
	picture, err := s.covers.Get(ctx, id, covers.Large)
	if err != nil || len(picture) == 0 {
		http.Redirect(w, r, "/icon.png", http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=604800")
	_, _ = w.Write(picture)
}
