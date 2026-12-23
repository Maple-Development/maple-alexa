package player

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

const (
	volumeGap    = 300 * time.Millisecond
	volumeRetry  = 1500 * time.Millisecond
	volumeSettle = 5 * time.Second
	volumeTries  = 6
)

type loudness struct {
	level  int
	before int
	at     time.Time
	unsent bool
	unsure bool
	again  bool
}

func (d *Device) setVolume(level int) {
	level = min(max(level, 0), 100)
	if !d.loud.unsent && !d.loud.unsure {
		d.loud.before = d.loud.level
	}
	d.loud.level, d.loud.at = level, time.Now()
	d.loud.unsent, d.loud.unsure, d.loud.again = true, true, false
	poke(d.volume)
}

func (d *Device) sendVolume(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.volume:
		}
		for tries := 0; tries < volumeTries; {
			d.mu.Lock()
			level, unsent := d.loud.level, d.loud.unsent
			d.loud.unsent = false
			d.mu.Unlock()
			if !unsent {
				break
			}
			sending, cancel := context.WithTimeout(ctx, speakTimeout)
			err := d.Speaker.SetVolume(sending, level)
			cancel()
			wait := volumeGap
			d.mu.Lock()
			d.loud.at = time.Now()
			if err != nil && !errors.Is(err, ErrByVoice) {
				tries++
				wait = volumeRetry * time.Duration(tries)
				d.loud.unsent = true
			}
			d.mu.Unlock()
			if tries == volumeTries {
				slog.Warn("couldn't change the volume", "device", d.Name, "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}
}

func (d *Device) hearVolume(level int) bool {
	if level < 0 || d.loud.unsent || d.loud.unsure && time.Since(d.loud.at) < volumeSettle {
		return false
	}
	if d.loud.unsure && level == d.loud.before && level != d.loud.level && !d.loud.again {
		d.loud.unsent, d.loud.again, d.loud.at = true, true, time.Now()
		poke(d.volume)
		return false
	}
	d.loud.unsure = false
	if level == d.loud.level {
		return false
	}
	d.loud.level = level
	return true
}
