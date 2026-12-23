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
)

func (d *Device) watch(ctx context.Context) {
	speaker, ok := d.Speaker.(Watched)
	if !ok {
		return
	}
	ticker := time.NewTicker(watchEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		d.mu.Lock()
		live := d.live
		d.mu.Unlock()
		if !live {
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

func same(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func (d *Device) Observe(state State) {
	d.mu.Lock()
	defer d.mu.Unlock()
	current := d.queue.current()
	if !d.live || current == nil || d.synced != d.turn || time.Since(d.settled) < settleFor {
		return
	}
	changed := false
	if state.Volume >= 0 && state.Volume != d.volume && d.volume == d.heard {
		d.volume, d.heard, changed = state.Volume, state.Volume, true
	}
	next := d.queue.find(d.upNext)
	switch {
	case same(state.Title, current.Title):
		changed = d.follow(state) || changed
	case next >= 0 && same(state.Title, d.queue.items[next].Title):
		d.advance(next)
		d.follow(state)
		changed = true
	case d.started || d.sounding:
		slog.Info("the speaker is playing something else", "device", d.Name)
		d.pause()
		d.live, d.sounding = false, false
		changed = true
	}
	if changed {
		d.updated()
	}
}

func (d *Device) follow(state State) bool {
	if !state.Playing {
		if !d.started {
			return false
		}
		d.position, d.started, d.want = state.Position, false, false
		d.sounding, d.quiet = false, time.Now()
		return true
	}
	if d.started && (state.Position-d.now()).Abs() <= drift {
		return false
	}
	d.position, d.since, d.started = state.Position, time.Now(), true
	d.want, d.sounding = true, true
	return true
}
