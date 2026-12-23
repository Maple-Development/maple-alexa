package player

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Maple-Development/maple-alexa/internal/covers"
	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

type pictures struct{}

func (pictures) Arrived() {}

func (pictures) Get(_ context.Context, id string, size covers.Size) ([]byte, error) {
	if id == song("c").ID {
		return nil, context.DeadlineExceeded
	}
	return []byte(string(size) + id[len(id)-2:]), nil
}

func (r *rig) ask(query maple.Query) string {
	r.t.Helper()
	data, err := json.Marshal(r.answer(r.t.Context(), query))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

func (r *rig) saveOn(album, artist, names string) {
	for _, track := range list(names) {
		track.Album, track.Artist = album, artist
		slot, err := r.Store.Reserve(1, songs.Unwanted)
		if err != nil {
			r.t.Fatal(err)
		}
		_, _ = slot.Write([]byte{0})
		if err := slot.Save(track, "mp3"); err != nil {
			r.t.Fatal(err)
		}
	}
}

func TestBrowsesSavedSongs(t *testing.T) {
	run(t, "", func(r *rig) {
		r.Artwork = pictures{}
		if got := r.ask(maple.Query{Type: "library"}); got != `{"albumCount":0,"playlists":[],"trackCount":0}` {
			t.Errorf("an empty library is %s", got)
		}
		r.saveOn("Glow", "Lanterns", "b a")
		r.saveOn("Arcade", "Lanterns", "c")
		r.saveOn("glow ", "Someone", "d")
		r.saveOn("", "Nobody", "e")
		library := r.ask(maple.Query{Type: "library"})
		if !strings.Contains(library, `"albumCount":2`) || !strings.Contains(library, `"name":"Saved songs","subtitle":"","count":5`) {
			t.Errorf("library is %s", library)
		}
		albums := r.ask(maple.Query{Type: "albums", Offset: 1, Limit: 5})
		if !strings.Contains(albums, `"subtitle":"Various artists","count":3`) || strings.Contains(albums, "Arcade") || !strings.Contains(albums, `"total":2`) {
			t.Errorf("albums are %s", albums)
		}
		tracks := r.ask(maple.Query{Type: "collection", Kind: "album", ID: albumID("GLOW"), Limit: 2})
		if strings.Count(tracks, `"title"`) != 2 || !strings.Contains(tracks, `"total":3`) {
			t.Errorf("tracks are %s", tracks)
		}
		if got := r.answer(t.Context(), maple.Query{Type: "collection", Kind: "album", ID: "gone"}); got != nil {
			t.Errorf("a missing album gave %v", got)
		}
		a, c := song("a").ID, song("c").ID
		art := r.ask(maple.Query{Type: "artwork", Items: []maple.ArtworkRef{{Kind: "track", ID: a}, {Kind: "track", ID: c}, {Kind: "playlist", ID: "saved"}, {Kind: "album", ID: "gone"}}})
		want := fmt.Sprintf(`{"artwork":{"album:gone":null,"playlist:saved":"data:image/jpeg;base64,MTI4NjE=","track:%s":"data:image/jpeg;base64,MTI4NjE=","track:%s":null}}`, a, c)
		if art != want {
			t.Errorf("artwork is %s", art)
		}
	})
}

func TestPlaysSavedSongs(t *testing.T) {
	run(t, "", func(r *rig) {
		r.saveOn("Glow", "Lanterns", "c a b")
		r.do(maple.Command{Type: "playCollection", Kind: "album", ID: albumID("Glow"), TrackID: song("b").ID}, "start, play b at 0")
		if state := r.state(); len(state.Queue) != 1 || state.Queue[0].Title != "c" || state.Source.Label != "Glow" {
			t.Errorf("state is %+v", state)
		}
		r.do(maple.Command{Type: "playCollection", Kind: "album", ID: "gone"}, "refused")
		reply := r.apply(maple.Command{Type: "playCollection", Kind: "library"})
		if state := r.state(); !reply.OK || !state.Shuffle || len(state.Queue) != 2 {
			t.Errorf("shuffled into %+v", state)
		}
	})
}
