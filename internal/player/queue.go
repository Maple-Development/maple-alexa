package player

import (
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
)

var lastKey atomic.Int64

func init() {
	lastKey.Store(time.Now().UnixMilli())
}

type entry struct {
	maple.Track
	key int64
}

type queue struct {
	items    []entry
	original []entry
	index    int
	shuffle  bool
	loop     string
	source   maple.Source
}

func newQueue() queue {
	return queue{loop: "off", source: maple.Source{Type: "custom"}}
}

func entries(tracks []maple.Track) []entry {
	list := make([]entry, len(tracks))
	for at, track := range tracks {
		list[at] = entry{track, lastKey.Add(1)}
	}
	return list
}

func tracksOf(list []entry) []maple.Track {
	tracks := make([]maple.Track, len(list))
	for at, item := range list {
		tracks[at] = item.Track
	}
	return tracks
}

func fromSnapshot(snapshot maple.Snapshot) queue {
	q := newQueue()
	q.items = entries(slices.Concat(snapshot.Before, []maple.Track{snapshot.Current}, snapshot.Queue))
	q.index = len(snapshot.Before)
	q.source = snapshot.Source
	q.shuffle = snapshot.Shuffle
	q.setLoop(snapshot.Loop)
	return q
}

func (q *queue) current() *entry {
	if q.index < 0 || q.index >= len(q.items) {
		return nil
	}
	return &q.items[q.index]
}

func (q *queue) find(key int64) int {
	return slices.IndexFunc(q.items, func(item entry) bool { return item.key == key })
}

func (q *queue) upcoming() []maple.Track {
	if q.current() == nil {
		return nil
	}
	return tracksOf(q.items[q.index+1:])
}

func (q *queue) from(at, by int) (int, bool) {
	next := at + by
	if len(q.items) == 0 {
		return 0, false
	}
	if next < 0 || next >= len(q.items) {
		if q.loop != "all" {
			return 0, false
		}
		next = (next%len(q.items) + len(q.items)) % len(q.items)
	}
	return next, true
}

func (q *queue) step(by int) bool {
	next, ok := q.from(q.index, by)
	if ok {
		q.index = next
	}
	return ok
}

func (q *queue) moveTo(at int) {
	if at > q.index+1 {
		item := q.items[at]
		q.items = slices.Insert(slices.Delete(slices.Clone(q.items), at, at+1), q.index+1, item)
		at = q.index + 1
	}
	q.index = at
}

func (q *queue) add(tracks []maple.Track, next bool) {
	added := entries(tracks)
	at := len(q.items)
	if next && q.current() != nil {
		at = q.index + 1
	}
	q.items = slices.Insert(slices.Clone(q.items), at, added...)
	if q.original != nil {
		q.original = append(q.original, added...)
	}
	q.source.Edited = true
}

func (q *queue) setLoop(mode string) {
	if mode == "all" || mode == "one" {
		q.loop = mode
	} else {
		q.loop = "off"
	}
}

func (q *queue) setShuffle(on bool) {
	current := q.current()
	if on == q.shuffle || current == nil {
		q.shuffle = on
		return
	}
	q.shuffle = on
	playing := *current
	if on {
		q.original = slices.Clone(q.items)
		rest := slices.Delete(slices.Clone(q.items), q.index, q.index+1)
		rand.Shuffle(len(rest), func(a, b int) { rest[a], rest[b] = rest[b], rest[a] })
		q.items, q.index = append([]entry{playing}, rest...), 0
		return
	}
	if q.original != nil {
		q.items, q.original = q.original, nil
		q.index = max(0, q.find(playing.key))
	}
}

func (q *queue) wanted() []maple.Track {
	if q.current() == nil {
		return nil
	}
	wanted := tracksOf(q.items[q.index:])
	if q.loop == "all" {
		wanted = append(wanted, tracksOf(q.items[:q.index])...)
	}
	return wanted
}
