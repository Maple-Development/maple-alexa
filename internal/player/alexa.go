package player

import (
	"context"
	"strconv"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
)

const (
	skipBefore = 20 * time.Second
	maxView    = 10
)

type Item struct {
	Key      string
	Track    maple.Track
	Offset   time.Duration
	Next     bool
	Previous bool
}

func (d *Device) item(at int, offset time.Duration) Item {
	entry := d.queue.items[at]
	_, next := d.queue.from(at, 1)
	_, previous := d.queue.from(at, -1)
	return Item{
		Key:      strconv.FormatInt(entry.key, 10),
		Track:    entry.Track,
		Offset:   offset,
		Next:     next,
		Previous: previous,
	}
}

func (d *Device) find(key string) int {
	number, err := strconv.ParseInt(key, 10, 64)
	if err != nil {
		return -1
	}
	return d.queue.find(number)
}

func (d *Device) after(at int) (int, bool) {
	for range d.queue.items {
		next, ok := d.queue.from(at, 1)
		if !ok {
			return 0, false
		}
		if !d.missing[d.queue.items[next].ID] {
			return next, true
		}
		at = next
	}
	return 0, false
}

func (d *Device) updated() {
	poke(d.control)
	poke(d.fetch)
	poke(d.report)
}

func (d *Device) Waiting() (time.Time, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.touched, d.queue.current() != nil
}

func (d *Device) load() Item {
	d.synced, d.live, d.sounding, d.want = d.turn, true, true, true
	d.started, d.upNext, d.leaving = false, 0, false
	d.lost = time.Time{}
	return d.item(d.queue.index, d.position)
}

func (d *Device) Begin() (Item, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.updated()
	d.skipMissing()
	if d.queue.current() == nil {
		return Item{}, false
	}
	d.position = d.now()
	return d.load(), true
}

func (d *Device) catchUp(key string) {
	at := d.find(key)
	if at >= 0 && at != d.queue.index {
		d.advance(at)
	}
}

func (d *Device) regain() {
	if !d.live {
		d.live, d.sounding, d.want = true, true, true
	}
	d.lost = time.Time{}
}

func (d *Device) advance(at int) {
	d.regain()
	d.queue.moveTo(at)
	d.position, d.since, d.started = 0, time.Now(), true
	d.settled = time.Now()
	d.upNext, d.leaving = 0, false
	d.startPlay()
}

func (d *Device) Following(key string) (Item, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.updated()
	if d.queue.current() == nil {
		return Item{}, false
	}
	if d.synced != d.turn {
		return d.load(), true
	}
	d.catchUp(key)
	current := d.queue.current()
	left := seconds(current.Duration) - d.now()
	leaving := left > skipBefore
	next, ok := d.queue.index, true
	if leaving || d.queue.loop != "one" {
		next, ok = d.after(d.queue.index)
	}
	if !ok {
		if leaving {
			d.stop()
		}
		return Item{}, false
	}
	d.upNext, d.leaving = d.queue.items[next].key, leaving
	return d.item(next, 0), true
}

func (d *Device) Preceding(key string) (Item, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.updated()
	if d.synced == d.turn {
		d.catchUp(key)
		if !d.queue.step(-1) {
			return Item{}, false
		}
		d.moveTo(0)
		d.playNew = true
	}
	if d.queue.current() == nil {
		return Item{}, false
	}
	return d.load(), true
}

func (d *Device) Jump(key string) (Item, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.updated()
	at := d.find(key)
	if at < 0 {
		return Item{}, false
	}
	d.queue.index = at
	d.moveTo(0)
	d.playNew = true
	return d.load(), true
}

func (d *Device) Item(key string) (Item, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	at := d.find(key)
	if at < 0 {
		return Item{}, false
	}
	return d.item(at, 0), true
}

func (d *Device) View() []Item {
	d.mu.Lock()
	defer d.mu.Unlock()
	var items []Item
	for at := d.queue.index; at >= 0 && at < len(d.queue.items) && len(items) < maxView; at++ {
		items = append(items, d.item(at, 0))
	}
	return items
}

func (d *Device) Modes() (shuffle bool, loop string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.queue.shuffle, d.queue.loop
}

func (d *Device) SetShuffle(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.updated()
	d.queue.setShuffle(on)
}

func (d *Device) SetLoop(mode string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.updated()
	d.queue.setLoop(mode)
}

func (d *Device) Fetched(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	current, at := d.queue.current(), d.find(key)
	if current == nil || at < 0 {
		return
	}
	switch {
	case at == d.queue.index && !d.started && d.want && d.synced == d.turn:
		d.started, d.since, d.settled = true, time.Now(), time.Now()
		d.playSeeking = false
		if !d.playActive || d.playNew {
			d.startPlay()
		} else {
			d.touchPlay()
		}
	case d.leaving && d.queue.items[at].key == d.upNext:
		d.advance(at)
	default:
		return
	}
	d.updated()
}

func (d *Device) stop() {
	d.position, d.started, d.want = 0, false, false
	d.live, d.sounding, d.lost = false, false, time.Time{}
	d.upNext, d.leaving = 0, false
	d.recalled = false
	d.stopPlay()
}

func (d *Device) finish() {
	if at := d.queue.find(d.upNext); d.upNext != 0 && at >= 0 {
		d.advance(at)
		return
	}
	d.queue.step(1)
	d.stop()
}

func (d *Device) reporting(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.report:
			d.remember()
			d.currentArtwork(ctx)
			d.sendState(ctx)
		}
	}
}
