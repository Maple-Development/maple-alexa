package player

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/socketio"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

type fakeSpeaker struct {
	log    []string
	echo   *Device
	refuse map[string]error
	deaf   bool
	key    string
}

func (s *fakeSpeaker) say(what string) error {
	s.log = append(s.log, what)
	return s.refuse[what]
}

func (s *fakeSpeaker) hear(item Item, ok bool) {
	if !ok {
		s.log = append(s.log, "nothing left")
		return
	}
	s.log = append(s.log, fmt.Sprintf("play %s at %.0f", item.Track.Title, item.Offset.Seconds()))
	s.key = item.Key
	s.echo.Fetched(item.Key)
}

func (s *fakeSpeaker) Start(context.Context) error {
	if err := s.say("start"); err != nil || s.deaf {
		return err
	}
	s.hear(s.echo.Begin())
	return nil
}

func (s *fakeSpeaker) Skip(context.Context) error {
	if err := s.say("skip"); err != nil || s.deaf {
		return err
	}
	s.hear(s.echo.Following(s.key))
	return nil
}

func (s *fakeSpeaker) Pause(context.Context) error  { return s.say("pause") }
func (s *fakeSpeaker) Resume(context.Context) error { return s.say("resume") }

func (s *fakeSpeaker) SetVolume(_ context.Context, volume int) error {
	return s.say(fmt.Sprint("volume ", volume))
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
	speaker := &fakeSpeaker{refuse: map[string]error{}}
	d := &Device{Name: "Echo", Client: client, Store: store, Speaker: speaker}
	speaker.echo = d
	d.Init()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go d.sendVolume(ctx)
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
	r.changed()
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

func run(t *testing.T, saved string, test func(r *rig)) {
	folder := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, folder)
		r.save(saved)
		test(r)
	})
}

func (r *rig) wait(length time.Duration, expected string) {
	r.t.Helper()
	time.Sleep(length)
	synctest.Wait()
	r.expect(fmt.Sprint("after ", length), expected)
}

func (r *rig) voice(what string, hear func(string) (Item, bool), expected string) {
	r.t.Helper()
	r.speaker.hear(hear(r.speaker.key))
	synctest.Wait()
	r.expect(what, expected)
}

func TestPlaysAndControls(t *testing.T) {
	run(t, "a b c", func(r *rig) {
		r.do(continuing("a", "b c", 30, true), "start, play a at 30")
		time.Sleep(10 * time.Second)
		r.shows("a", true, 40)
		r.do(do("toggle"), "pause")
		time.Sleep(time.Minute)
		r.shows("a", false, 40)
		r.do(do("pause"), "")
		r.do(do("play"), "resume")
		r.shows("a", true, 40)
		r.do(do("play"), "")
		r.do(maple.Command{Type: "seek", Position: 12}, "skip, play a at 12")
		r.do(maple.Command{Type: "volume", Volume: 20.4}, "volume 20")
		r.do(do("next"), "skip, play b at 0")
		time.Sleep(5 * time.Second)
		r.do(do("previous"), "skip, play b at 0")
		r.do(do("previous"), "skip, play a at 0")
		r.do(maple.Command{Type: "playIndex", Index: 1}, "skip, play c at 0")
		r.do(maple.Command{Type: "playIndex", Index: 5}, "refused")
		r.do(do("dance"), "refused")
		r.do(do("next"), "pause")
		r.shows("c", false, 0)
		r.do(continuing("b", "", 0, true), "skip, play b at 0")
	})
}

func TestMovesOnWhenASongEnds(t *testing.T) {
	run(t, "a b", func(r *rig) {
		r.do(continuing("a", "b", 0, true), "start, play a at 0")
		time.Sleep(95 * time.Second)
		r.voice("next is loaded early", r.Following, "play b at 0")
		r.shows("a", true, 95)
		r.wait(5*time.Second, "")
		r.shows("b", true, 0)
		time.Sleep(95 * time.Second)
		r.voice("nothing is left", r.Following, "nothing left")
		r.wait(20*time.Second, "")
		r.shows("b", false, 0)
		r.do(do("play"), "start, play b at 0")
		r.do(maple.Command{Type: "loop", Mode: "one"}, "")
		time.Sleep(95 * time.Second)
		r.voice("the same song repeats", r.Following, "play b at 0")
		r.wait(6*time.Second, "")
		r.shows("b", true, 1)
		r.do(maple.Command{Type: "loop", Mode: "all"}, "")
		time.Sleep(95 * time.Second)
		r.voice("the queue repeats", r.Following, "play a at 0")
		r.wait(6*time.Second, "")
		r.shows("a", true, 2)
	})
}

func TestFollowsTheVoice(t *testing.T) {
	run(t, "a b c", func(r *rig) {
		r.do(continuing("a", "b c", 0, false), "")
		r.speaker.hear(r.Begin())
		synctest.Wait()
		r.expect("asked for by voice", "play a at 0")
		r.shows("a", true, 0)
		time.Sleep(10 * time.Second)
		r.voice("next", r.Following, "play b at 0")
		r.shows("b", true, 0)
		r.voice("previous", r.Preceding, "play a at 0")
		r.shows("a", true, 0)
		r.voice("previous at the start", r.Preceding, "nothing left")
		r.voice("jump", func(string) (Item, bool) { return r.Jump(r.View()[2].Key) }, "play c at 0")
		r.shows("c", true, 0)
		r.voice("next at the end", r.Following, "nothing left")
		r.shows("c", false, 0)
	})
}

func TestAnswersWithWhatMapleWantsNow(t *testing.T) {
	run(t, "a b c d", func(r *rig) {
		r.do(continuing("a", "b", 0, true), "start, play a at 0")
		time.Sleep(90 * time.Second)
		r.voice("b is loaded early", r.Following, "play b at 0")
		r.do(maple.Command{Type: "enqueue", Tracks: list("c"), Next: true}, "")
		r.wait(10*time.Second, "")
		r.shows("b", true, 0)
		if state := r.state(); len(state.Queue) != 1 || state.Queue[0].Title != "c" {
			t.Errorf("lost the added song: %+v", state.Queue)
		}
		r.do(maple.Command{Type: "enqueue", Tracks: list("d"), Next: true}, "")
		r.voice("skips to the newest song", r.Following, "play d at 0")
	})
}

func TestTriesAgain(t *testing.T) {
	run(t, "a b", func(r *rig) {
		r.do(continuing("a", "b", 0, true), "start, play a at 0")
		r.speaker.deaf = true
		r.do(do("next"), "skip")
		r.speaker.deaf = false
		r.wait(7*time.Second, "start, play b at 0")
		r.speaker.deaf = true
		r.do(do("previous"), "skip")
		r.wait(30*time.Second, "start")
		r.shows("a", false, 0)
		r.speaker.deaf = false
		r.do(do("play"), "start, play a at 0")
		r.speaker.refuse["skip"] = context.DeadlineExceeded
		r.do(do("next"), "skip, start, play b at 0")
		r.do(do("pause"), "pause")
		time.Sleep(11 * time.Minute)
		r.do(do("play"), "start, play b at 0")
	})
}

func TestWaitsForAVoice(t *testing.T) {
	run(t, "a b", func(r *rig) {
		for _, what := range []string{"start", "skip", "pause", "resume"} {
			r.speaker.refuse[what] = ErrByVoice
		}
		r.do(continuing("a", "b", 20, true), "start")
		r.wait(time.Hour, "")
		r.shows("a", false, 20)
		r.speaker.hear(r.Begin())
		r.expect("asked for by voice", "play a at 20")
		r.do(do("pause"), "pause")
		r.do(do("play"), "resume")
		r.do(do("next"), "skip, start")
		r.voice("next", r.Following, "play b at 0")
		r.shows("b", true, 0)
	})
}

func TestWaitsForSongsToArrive(t *testing.T) {
	run(t, "a", func(r *rig) {
		r.do(continuing("b", "c d", 20, true), "")
		r.shows("b", false, 20)
		r.save("b")
		r.expect("b arrived", "start, play b at 20")
		r.save("d")
		r.expect("d arrived", "")
		r.do(do("next"), "pause")
		r.shows("c", false, 0)
		r.giveUp([]string{song("c").ID})
		synctest.Wait()
		r.expect("c is missing", "skip, play d at 0")
		r.do(continuing("e", "f", 0, true), "pause")
		r.giveUp([]string{song("e").ID, song("f").ID})
		synctest.Wait()
		r.expect("everything is missing", "")
		r.shows("f", false, 0)
	})
}

func TestAddsToTheQueue(t *testing.T) {
	run(t, "a b c", func(r *rig) {
		r.do(maple.Command{Type: "enqueue"}, "refused")
		if _, ok := r.Begin(); ok {
			t.Error("started an empty queue")
		}
		r.do(maple.Command{Type: "enqueue", Tracks: list("a")}, "start, play a at 0")
		r.do(maple.Command{Type: "enqueue", Tracks: list("b")}, "")
		r.do(maple.Command{Type: "enqueue", Tracks: list("c"), Next: true}, "")
		if state := r.state(); len(state.Queue) != 2 || state.Queue[0].Title != "c" {
			t.Errorf("queue is %+v", state.Queue)
		}
		r.do(continuing("b", "", 0, false), "pause")
		r.do(do("play"), "skip, play b at 0")
	})
}

func TestWatchesTheSpeaker(t *testing.T) {
	run(t, "a b c", func(r *rig) {
		see := func(title string, playing bool, at time.Duration, volume int) {
			t.Helper()
			r.Observe(State{Playing: playing, Paused: !playing, Title: title, Position: at * time.Second, Volume: volume})
			synctest.Wait()
		}
		r.do(continuing("a", "b c", 0, true), "start, play a at 0")
		see("Something else", true, 0, 10)
		r.shows("a", true, 0)
		time.Sleep(10 * time.Second)
		see("A", true, 11, 35)
		r.shows("a", true, 10)
		if r.state().Volume != 35 {
			t.Error("missed the volume")
		}
		see("a", true, 4, -1)
		r.shows("a", true, 4)
		see("a", false, 5, -1)
		r.shows("a", false, 5)
		r.expect("paused by voice", "")
		r.do(do("play"), "resume")
		time.Sleep(10 * time.Second)
		see("a", false, 15, -1)
		see("a", true, 16, -1)
		r.shows("a", true, 16)
		r.expect("resumed by voice", "")
		time.Sleep(80 * time.Second)
		r.voice("b is loaded early", r.Following, "play b at 0")
		see("b", true, 3, -1)
		r.shows("b", true, 3)
		time.Sleep(10 * time.Second)
		see("The news", true, 0, -1)
		r.shows("b", true, 13)
		time.Sleep(12 * time.Second)
		see("The news", true, 12, -1)
		r.shows("b", false, 25)
		r.expect("another app took over", "")
		r.do(do("play"), "start, play b at 25")
	})
}

func TestNeverDropsTheLastVolume(t *testing.T) {
	run(t, "a", func(r *rig) {
		volume := func(level float64) { r.apply(maple.Command{Type: "volume", Volume: level}) }
		hear := func(level int) {
			t.Helper()
			r.Observe(State{Volume: level})
			synctest.Wait()
		}
		for level := 49.0; level >= 20; level-- {
			volume(level)
		}
		synctest.Wait()
		r.expect("dragged", "volume 20")
		volume(35)
		volume(40)
		hear(50)
		r.wait(time.Second, "volume 40")
		if r.state().Volume != 40 {
			t.Errorf("went back to %d", r.state().Volume)
		}
		hear(20)
		r.shows("", false, 0)
		time.Sleep(6 * time.Second)
		hear(50)
		r.expect("it never arrived", "volume 40")
		time.Sleep(6 * time.Second)
		hear(40)
		hear(65)
		if r.state().Volume != 65 {
			t.Errorf("missed a change by voice: %d", r.state().Volume)
		}
		r.expect("changed by voice", "")
		r.speaker.refuse["volume 10"] = context.DeadlineExceeded
		volume(10)
		r.wait(2*time.Second, "volume 10, volume 10")
		delete(r.speaker.refuse, "volume 10")
		r.wait(time.Minute, "volume 10")
	})
}

func TestCarriesOnAfterARestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queue.json")
	run(t, "a b c", func(r *rig) {
		r.Memory = file
		again := func(after time.Duration) *Device {
			r.remember()
			time.Sleep(after)
			d := &Device{Name: "Echo", Store: r.Store, Memory: file}
			d.Init()
			return d
		}
		check := func(d *Device, title string, playing bool, position float64) {
			t.Helper()
			if state := d.state(); state.Track == nil || state.Track.Title != title || state.Playing != playing || state.Position != position {
				t.Errorf("came back as %+v %+v", state.Track, state)
			}
		}
		if state := again(0).state(); state.Track != nil {
			t.Errorf("came back with %+v", state.Track)
		}
		r.do(continuing("a", "b c", 20, true), "start, play a at 20")
		key := r.speaker.key
		time.Sleep(10 * time.Second)
		d := again(5 * time.Second)
		check(d, "a", true, 35)
		time.Sleep(60 * time.Second)
		if next, ok := d.Following(key); !ok || next.Track.Title != "b" {
			t.Errorf("then plays %+v, %v", next, ok)
		}
		r.do(do("pause"), "pause")
		check(again(time.Hour), "a", false, 95)
		r.do(do("play"), "start, play a at 95")
		check(again(time.Hour), "a", false, 95)
		if err := os.WriteFile(file, []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.Memory = ""
		if state := again(0).state(); state.Track != nil {
			t.Errorf("a damaged file came back with %+v", state.Track)
		}
	})
}

func TestShortensNames(t *testing.T) {
	for name, want := range map[string]string{
		"DietPi":                         "DietPi",
		strings.Repeat("a", 41):          strings.Repeat("a", 40),
		strings.Repeat("a", 39) + "🎵":    strings.Repeat("a", 39),
		strings.Repeat("é", 40):          strings.Repeat("é", 40),
		strings.Repeat("a", 39) + " and": strings.Repeat("a", 39),
	} {
		if got := short(name); got != want {
			t.Errorf("%q became %q", name, got)
		}
	}
}
