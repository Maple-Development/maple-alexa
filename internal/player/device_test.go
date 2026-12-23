package player

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Cattn/maple-alexa/internal/maple"
	"github.com/Cattn/maple-alexa/internal/socketio"
	"github.com/Cattn/maple-alexa/internal/songs"
)

type fakeSpeaker struct {
	log      []string
	finished func(id string)
}

func (s *fakeSpeaker) OnFinished(handler func(id string)) { s.finished = handler }

func (s *fakeSpeaker) Play(_ context.Context, song songs.Song, _ string, at time.Duration) error {
	s.log = append(s.log, fmt.Sprintf("play %s at %.0f", song.Title, at.Seconds()))
	return nil
}

func (s *fakeSpeaker) Pause(context.Context) error {
	s.log = append(s.log, "pause")
	return nil
}

func (s *fakeSpeaker) SetVolume(_ context.Context, volume int) error {
	s.log = append(s.log, fmt.Sprint("volume ", volume))
	return nil
}

type rig struct {
	*Device
	t       *testing.T
	speaker *fakeSpeaker
}

func song(name string) maple.Track {
	return maple.Track{ID: fmt.Sprintf("00000000-0000-4000-8000-%012x", name[0]), Title: name, Duration: 100}
}

func list(names string) []maple.Track {
	var all []maple.Track
	for name := range strings.FieldsSeq(names) {
		all = append(all, song(name))
	}
	return all
}

func newRig(t *testing.T, folder string) *rig {
	store, err := songs.Open(folder, 1000)
	if err != nil {
		t.Fatal(err)
	}
	client, err := socketio.New("http://maple.invalid", maple.PersonalToken("x"))
	if err != nil {
		t.Fatal(err)
	}
	speaker := &fakeSpeaker{}
	d := &Device{Name: "Echo", Client: client, Store: store, Speaker: speaker, queue: newQueue(), volume: 50, missing: map[string]bool{}}
	d.control, d.fetch = make(chan struct{}, 1), make(chan struct{}, 1)
	speaker.OnFinished(d.finished)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { d.drive(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &rig{d, t, speaker}
}

func (r *rig) save(names string) {
	for _, track := range list(names) {
		slot, err := r.Store.Reserve(1, songs.Unwanted)
		if err != nil {
			r.t.Fatal(err)
		}
		_, _ = slot.Write([]byte{0})
		if err := slot.Save(track, "mp3"); err != nil {
			r.t.Fatal(err)
		}
	}
	poke(r.control)
	synctest.Wait()
}

func (r *rig) do(command maple.Command, expected string) {
	r.t.Helper()
	r.speaker.log = nil
	reply := r.apply(command)
	if !reply.OK {
		r.speaker.log = append(r.speaker.log, "refused")
	}
	r.changed(context.Background())
	synctest.Wait()
	r.expect(command.Type, expected)
}

func (r *rig) expect(when, expected string) {
	r.t.Helper()
	if got := strings.Join(r.speaker.log, ", "); got != expected {
		r.t.Errorf("%s: got %q, wanted %q", when, got, expected)
	}
	r.speaker.log = nil
}

func (r *rig) shows(title string, playing bool, position float64) {
	r.t.Helper()
	state := r.state()
	got := ""
	if state.Track != nil {
		got = state.Track.Title
	}
	if got != title || state.Playing != playing || state.Position != position {
		r.t.Errorf("shows %q playing %v at %v, wanted %q playing %v at %v", got, state.Playing, state.Position, title, playing, position)
	}
}

func continuing(current, after string, position float64, playing bool) maple.Command {
	return maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: song(current), Queue: list(after), Position: position, Playing: playing, Loop: "off"}}
}

func do(kind string) maple.Command { return maple.Command{Type: kind} }

func TestPlaysAndControls(t *testing.T) {
	folder := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, folder)
		r.save("a b c")
		r.do(continuing("a", "b c", 30, true), "play a at 30")
		time.Sleep(10 * time.Second)
		r.shows("a", true, 40)
		r.do(do("toggle"), "pause")
		time.Sleep(time.Minute)
		r.shows("a", false, 40)
		r.do(do("pause"), "")
		r.do(do("play"), "play a at 40")
		r.do(do("play"), "")
		r.do(maple.Command{Type: "seek", Position: 12}, "play a at 12")
		r.do(maple.Command{Type: "volume", Volume: 20.4}, "volume 20")
		r.do(do("next"), "play b at 0")
		time.Sleep(5 * time.Second)
		r.do(do("previous"), "play b at 0")
		r.do(do("previous"), "play a at 0")
		r.do(maple.Command{Type: "playIndex", Index: 1}, "play c at 0")
		r.do(maple.Command{Type: "playIndex", Index: 5}, "refused")
		r.do(do("dance"), "refused")
		r.do(do("next"), "pause")
		r.shows("c", false, 0)
	})
}

func TestMovesOnWhenASongFinishes(t *testing.T) {
	folder := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, folder)
		r.save("a b")
		r.do(continuing("a", "b", 0, true), "play a at 0")
		finish := func(name, expected string) {
			t.Helper()
			r.speaker.finished(song(name).ID)
			synctest.Wait()
			r.expect("finished "+name, expected)
		}
		finish("b", "")
		finish("a", "play b at 0")
		finish("a", "")
		r.do(maple.Command{Type: "loop", Mode: "one"}, "")
		finish("b", "play b at 0")
		r.do(maple.Command{Type: "loop", Mode: "all"}, "")
		finish("b", "play a at 0")
		r.do(maple.Command{Type: "loop", Mode: "off"}, "")
		finish("a", "play b at 0")
		finish("b", "pause")
		r.shows("b", false, 0)
	})
}

func TestWaitsForSongsToArrive(t *testing.T) {
	folder := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, folder)
		r.save("a")
		r.do(continuing("b", "c d", 20, true), "")
		r.shows("b", false, 20)
		r.save("b")
		r.expect("b arrived", "play b at 20")
		r.save("d")
		r.expect("d arrived", "")
		r.do(do("next"), "pause")
		r.shows("c", false, 0)
		r.giveUp([]string{song("c").ID})
		synctest.Wait()
		r.expect("c is missing", "play d at 0")
		r.do(continuing("e", "f", 0, true), "pause")
		r.giveUp([]string{song("e").ID, song("f").ID})
		synctest.Wait()
		r.expect("everything is missing", "")
		r.shows("f", false, 0)
	})
}

func TestAddsToTheQueue(t *testing.T) {
	folder := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, folder)
		r.save("a b c")
		r.do(maple.Command{Type: "enqueue"}, "refused")
		r.do(maple.Command{Type: "enqueue", Tracks: list("a")}, "play a at 0")
		r.do(maple.Command{Type: "enqueue", Tracks: list("b")}, "")
		r.do(maple.Command{Type: "enqueue", Tracks: list("c"), Next: true}, "")
		if state := r.state(); len(state.Queue) != 2 || state.Queue[0].Title != "c" {
			t.Errorf("queue is %+v", state.Queue)
		}
		r.do(continuing("b", "", 0, false), "pause")
		r.do(do("play"), "play b at 0")
	})
}
