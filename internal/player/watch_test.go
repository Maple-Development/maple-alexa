package player

import (
	"testing"
	"testing/synctest"
	"time"
)

func watching(t *testing.T, check func(r *rig, polls func(count int, state State))) {
	run(t, "a b c", func(r *rig) {
		r.do(continuing("a", "b c", 0, true), "start, play a at 0")
		time.Sleep(20 * time.Second)
		check(r, func(count int, state State) {
			state.Volume = -1
			for range count {
				r.Observe(state)
				synctest.Wait()
				time.Sleep(watchEvery)
				if state.Playing {
					state.Position += watchEvery
				}
			}
		})
	})
}

func TestIgnoresShortGlitches(t *testing.T) {
	for name, odd := range map[string]State{
		"another title":    {Playing: true, Title: "Old song", Position: 90 * time.Second, Length: 200 * time.Second},
		"no title":         {Playing: true},
		"nothing at all":   {},
		"another one held": {Paused: true, Title: "Old song", Position: 3 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			watching(t, func(r *rig, polls func(int, State)) {
				polls(2, odd)
				r.shows("a", true, 28)
				polls(1, State{Playing: true, Title: "a", Position: 28 * time.Second})
				polls(2, odd)
				r.shows("a", true, 40)
				r.expect("glitched", "")
				r.do(do("pause"), "pause")
			})
		})
	}
}

func TestIgnoresAMomentWithoutPlaying(t *testing.T) {
	watching(t, func(r *rig, polls func(int, State)) {
		polls(1, State{Title: "a", Position: 20 * time.Second})
		r.shows("a", true, 24)
		polls(1, State{Playing: true, Title: "a", Position: 24 * time.Second})
		polls(1, State{Title: "a", Position: 28 * time.Second})
		r.shows("a", true, 32)
		polls(1, State{Title: "a", Position: 28 * time.Second})
		r.shows("a", false, 28)
	})
}

func TestNoticesRealPauses(t *testing.T) {
	watching(t, func(r *rig, polls func(int, State)) {
		polls(1, State{Paused: true, Title: "a", Position: 21 * time.Second})
		r.shows("a", false, 21)
		polls(1, State{Playing: true, Title: "a", Position: 21 * time.Second})
		r.shows("a", true, 25)
		r.expect("paused and resumed by voice", "")
	})
}

func TestNoticesAnotherSource(t *testing.T) {
	for name, other := range map[string]State{
		"a song":            {Playing: true, Title: "Boogie Shoes", Length: 130 * time.Second},
		"a similar length":  {Playing: true, Title: "Boogie Shoes", Length: 100 * time.Second},
		"at the same point": {Playing: true, Title: "Boogie Shoes", Position: 20 * time.Second, Length: 130 * time.Second},
		"a radio station":   {Playing: true, Title: "The news"},
		"nothing any more":  {},
		"another one, held": {Paused: true, Title: "Boogie Shoes", Position: 63 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			watching(t, func(r *rig, polls func(int, State)) {
				polls(3, other)
				r.shows("a", true, 32)
				polls(1, other)
				r.shows("a", false, 32)
				r.expect("another source", "")
				time.Sleep(time.Minute)
				polls(1, other)
				r.shows("a", false, 32)
				r.do(do("play"), "start, play a at 32")
			})
		})
	}
}

func TestKnowsASongByAnotherTitle(t *testing.T) {
	for name, reported := range map[string]State{
		"censored":  {Title: "*"},
		"renamed":   {Title: "Something cleaner", Length: 101 * time.Second},
		"no length": {Title: "Something cleaner"},
	} {
		t.Run(name, func(t *testing.T) {
			watching(t, func(r *rig, polls func(int, State)) {
				reported.Playing, reported.Position = true, 21*time.Second
				polls(10, reported)
				r.shows("a", true, 60)
				reported.Position = 5 * time.Second
				polls(1, reported)
				r.shows("a", true, 9)
				reported.Playing, reported.Paused = false, true
				polls(1, reported)
				r.shows("a", false, 5)
				r.expect("renamed", "")
			})
		})
	}
}

func TestFollowsARenamedNextSong(t *testing.T) {
	watching(t, func(r *rig, polls func(int, State)) {
		time.Sleep(74 * time.Second)
		r.voice("b is loaded early", r.Following, "play b at 0")
		polls(1, State{Playing: true, Title: "Something cleaner", Length: 100 * time.Second})
		r.shows("b", true, 4)
		time.Sleep(6 * time.Second)
		polls(5, State{Playing: true, Title: "Something cleaner", Position: 10 * time.Second, Length: 100 * time.Second})
		r.shows("b", true, 30)
	})
}

func TestRecoversFromAFalseAlarm(t *testing.T) {
	odd := State{Playing: true, Title: "Old song", Position: 90 * time.Second, Length: 200 * time.Second}
	t.Run("on the same song", func(t *testing.T) {
		watching(t, func(r *rig, polls func(int, State)) {
			polls(4, odd)
			r.shows("a", false, 32)
			time.Sleep(4 * time.Second)
			polls(1, State{Playing: true, Title: "a", Position: 40 * time.Second})
			r.shows("a", true, 44)
			r.expect("recovered", "")
			r.do(do("pause"), "pause")
			r.do(do("play"), "resume")
		})
	})
	t.Run("on the next song", func(t *testing.T) {
		watching(t, func(r *rig, polls func(int, State)) {
			polls(4, odd)
			r.voice("skipped by voice", r.Following, "play b at 0")
			r.shows("b", true, 0)
			r.do(do("pause"), "pause")
			r.do(do("play"), "resume")
		})
	})
}

func TestComparesTitles(t *testing.T) {
	for _, pair := range []struct {
		reported, title string
		same            bool
	}{
		{" Night  drive ", "Night Drive", true},
		{"all-american b***h (live)", "all-american bitch (live)", true},
		{"", "Night Drive", false},
		{"Night Drive 2", "Night Drive", false},
		{"***", "Night Drive", false},
	} {
		if got := same(pair.reported, pair.title); got != pair.same {
			t.Errorf("%q and %q: %v", pair.reported, pair.title, got)
		}
	}
}
