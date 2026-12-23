package songs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
)

func id(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
}

func open(t *testing.T, folder string, limit int64) *Store {
	t.Helper()
	store, err := Open(folder, limit)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func add(store *Store, n int, size int, rank int) error {
	slot, err := store.Reserve(int64(size), rank)
	if err != nil {
		return err
	}
	if _, err := slot.Write(make([]byte, size)); err != nil {
		return err
	}
	return slot.Save(maple.Track{ID: id(n), Title: fmt.Sprint("Song ", n)}, "mp3")
}

func has(store *Store, wanted ...int) error {
	for n := range 10 {
		_, got := store.Get(id(n))
		want := false
		for _, other := range wanted {
			want = want || other == n
		}
		if got != want {
			return fmt.Errorf("song %d: got %v, want %v", n, got, want)
		}
	}
	return nil
}

func TestRemovesTheSongsPlayedLongestAgo(t *testing.T) {
	store := open(t, t.TempDir(), 30)
	for n := range 3 {
		if err := add(store, n, 10, Unwanted); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	store.Use(id(0))
	if err := add(store, 3, 10, Unwanted); err != nil {
		t.Fatal(err)
	}
	if err := has(store, 0, 2, 3); err != nil {
		t.Error(err)
	}
	if files, _ := filepath.Glob(filepath.Join(store.folder, "*.mp3")); len(files) != 3 {
		t.Errorf("%d files left", len(files))
	}
}

func TestKeepsSongsThatPlaySooner(t *testing.T) {
	store := open(t, t.TempDir(), 30)
	store.Keep("kitchen", []string{id(0), id(1), id(2), id(3)})
	for _, n := range []int{1, 2, 3} {
		if err := add(store, n, 10, store.Rank(id(n))); err != nil {
			t.Fatal(err)
		}
	}
	if err := add(store, 0, 10, store.Rank(id(0))); err != nil {
		t.Fatal(err)
	}
	if err := has(store, 0, 1, 2); err != nil {
		t.Error(err)
	}
	if err := add(store, 3, 10, store.Rank(id(3))); !errors.Is(err, ErrNoRoom) {
		t.Errorf("made room for a later song: %v", err)
	}
	store.Keep("kitchen", nil)
	store.Keep("bedroom", []string{id(2)})
	for _, n := range []int{4, 5} {
		if err := add(store, n, 10, Unwanted); err != nil {
			t.Fatal(err)
		}
	}
	if err := has(store, 2, 4, 5); err != nil {
		t.Error(err)
	}
}

func TestCountsSongsStillArriving(t *testing.T) {
	store := open(t, t.TempDir(), 20)
	slot, err := store.Reserve(15, Unwanted)
	if err != nil {
		t.Fatal(err)
	}
	if err := add(store, 1, 10, Unwanted); !errors.Is(err, ErrNoRoom) {
		t.Errorf("went over the limit: %v", err)
	}
	slot.Discard()
	slot.Discard()
	if err := add(store, 1, 10, Unwanted); err != nil {
		t.Error(err)
	}
	if err := add(store, 2, 21, Unwanted); !errors.Is(err, ErrNoRoom) {
		t.Errorf("accepted a song over the limit: %v", err)
	}
	if err := has(store, 1); err != nil {
		t.Error("removed songs for one that can't fit:", err)
	}
}

func TestRefusesUnsafeNames(t *testing.T) {
	store := open(t, t.TempDir(), 100)
	for _, unsafe := range [][2]string{{"../../evil", "mp3"}, {id(1), "../mp3"}, {id(1), "a/b"}, {"", "mp3"}, {id(1), ""}} {
		slot, err := store.Reserve(5, Unwanted)
		if err != nil {
			t.Fatal(err)
		}
		if err := slot.Save(maple.Track{ID: unsafe[0]}, unsafe[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v gave %v", unsafe, err)
		}
	}
	if entries, _ := os.ReadDir(store.folder); len(entries) != 0 {
		t.Errorf("left %d files behind", len(entries))
	}
}

func TestReopens(t *testing.T) {
	folder := t.TempDir()
	store := open(t, folder, 100)
	for _, n := range []int{1, 2, 3} {
		if err := add(store, n, 10, Unwanted); err != nil {
			t.Fatal(err)
		}
	}
	slot, err := store.Reserve(5, Unwanted)
	if err != nil {
		t.Fatal(err)
	}
	_ = slot.Close()
	song, _ := store.Get(id(2))
	_ = os.WriteFile(store.Path(song), []byte("cut"), 0o600)
	notes := filepath.Join(folder, "notes.txt")
	_ = os.WriteFile(notes, nil, 0o600)
	store = open(t, folder, 100)
	if err := has(store, 1, 3); err != nil {
		t.Error(err)
	}
	if song, _ := store.Get(id(1)); song.Title != "Song 1" {
		t.Errorf("lost its details: %+v", song)
	}
	if _, err := os.Stat(notes); err != nil {
		t.Error("removed a file that isn't ours")
	}
	if left, _ := filepath.Glob(filepath.Join(folder, ".partial-*")); len(left) > 0 {
		t.Errorf("left %v behind", left)
	}
	_ = os.WriteFile(filepath.Join(folder, "songs.json"), []byte("{broken"), 0o600)
	if err := has(open(t, folder, 100)); err != nil {
		t.Error(err)
	}
}
