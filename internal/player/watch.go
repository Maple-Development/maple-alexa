package player

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

const (
	watchEvery = 4 * time.Second
	settleFor  = 6 * time.Second
	drift      = 2 * time.Second
	nearby     = 10 * time.Second
	stoppedFor = 3 * time.Second
	otherFor   = 10 * time.Second
	regainFor  = 2 * time.Minute
)

func (d *Device) watch(ctx context.Context) {
	speaker, ok := d.Speaker.(Watched)
	if !ok {
		return
	}
	ticker := time.NewTicker(watchEvery)
	defer ticker.Stop()
	for first := true; ; first = false {
		d.mu.Lock()
		live := d.live || d.loud.unsure || time.Since(d.lost) < regainFor
		d.mu.Unlock()
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
		if !live && !first {
			continue
		}
		asking, cancel := context.WithTimeout(ctx, speakTimeout)
		state, err := speaker.State(asking)
		cancel()
		if err != nil {
			slog.Debug("couldn't check the speaker", "device", d.Name, "error", err)
			continue
		}
		d.Observe(state)
	}
}

func same(reported, title string) bool {
	heard := []rune(strings.Join(strings.Fields(reported), " "))
	wanted := []rune(strings.Join(strings.Fields(title), " "))
	if len(heard) != len(wanted) {
		return false
	}
	for at, letter := range heard {
		if letter != '*' && !strings.EqualFold(string(letter), string(wanted[at])) {
			return false
		}
	}
	return true
}

func (d *Device) playing(state State, song entry, position time.Duration) bool {
	if strings.TrimSpace(state.Title) == "" {
		return false
	}
	if same(state.Title, song.Title) || d.alias == (alias{song.key, state.Title}) {
		return true
	}
	if !state.Playing || !d.started {
		return false
	}
	apart, allowed := (state.Position - position).Abs(), drift
	if state.Length > 0 && song.Duration > 0 {
		if (state.Length - seconds(song.Duration)).Abs() > drift {
			return false
		}
		allowed = nearby
	}
	if apart > allowed {
		return false
	}
	slog.Info("the speaker calls this song something else", "device", d.Name, "title", song.Title, "reported", state.Title)
	d.alias = alias{song.key, state.Title}
	return true
}

func (d *Device) oddFor(limit time.Duration) bool {
	if d.odd.IsZero() {
		d.odd = time.Now()
	}
	return time.Since(d.odd) >= limit
}

func (d *Device) Observe(state State) {
	d.mu.Lock()
	defer d.mu.Unlock()
	changed := d.hearVolume(state.Volume)
	defer func() {
		if changed {
			d.updated()
		}
	}()
	current := d.queue.current()
	if current == nil || d.synced != d.turn || time.Since(d.settled) < settleFor {
		d.odd = time.Time{}
		return
	}
	if !d.live && (d.lost.IsZero() || !state.Playing) {
		return
	}
	song := d.queue.items[d.queue.index]
	next := d.queue.find(d.upNext)
	switch {
	case d.playing(state, song, d.now()):
		d.regain()
		changed = d.follow(state) || changed
	case next >= 0 && d.playing(state, d.queue.items[next], d.now()-seconds(current.Duration)):
		d.advance(next)
		d.odd = time.Time{}
		d.follow(state)
		changed = true
	case !d.started && !d.sounding, state.Playing && strings.TrimSpace(state.Title) == "":
		d.odd = time.Time{}
	case d.oddFor(otherFor):
		slog.Info("the speaker is playing something else", "device", d.Name, "title", current.Title, "reported", state.Title, "playing", state.Playing)
		d.pause()
		d.live, d.sounding = false, false
		d.odd, d.lost = time.Time{}, time.Now()
		d.stopPlay()
		changed = true
	}
}

func (d *Device) follow(state State) bool {
	if !state.Playing {
		if !d.started || !state.Paused && !d.oddFor(stoppedFor) {
			return false
		}
		d.odd = time.Time{}
		d.position, d.started, d.want = state.Position, false, false
		d.sounding, d.quiet = false, time.Now()
		if !state.Paused {
			d.stopPlay()
		} else if d.playActive {
			d.touchPlay()
		}
		return true
	}
	d.odd = time.Time{}
	if d.started && (state.Position-d.now()).Abs() <= drift {
		return false
	}
	d.position, d.since, d.started = state.Position, time.Now(), true
	d.want, d.sounding = true, true
	if d.playActive {
		d.touchPlay()
	} else if !d.recalled {
		if current := d.queue.current(); current != nil && d.playSeq > 0 && d.playTrack.ID == current.ID {
			d.playActive = true
			d.touchPlay()
		} else {
			d.startPlay()
		}
	}
	return true
}
