package player

import (
	"math/rand/v2"
	"slices"

	"github.com/Cattn/maple-alexa/internal/maple"
)

type queue struct {
	items    []maple.Track
	original []maple.Track
	index    int
	shuffle  bool
	loop     string
	source   maple.Source
}

func newQueue() queue {
	return queue{loop: "off", source: maple.Source{Type: "custom"}}
}

func fromSnapshot(snapshot maple.Snapshot) queue {
	q := newQueue()
	q.items = slices.Concat(snapshot.Before, []maple.Track{snapshot.Current}, snapshot.Queue)
	q.index = len(snapshot.Before)
	q.source = snapshot.Source
	q.shuffle = snapshot.Shuffle
	q.setLoop(snapshot.Loop)
	return q
}

func (q *queue) current() *maple.Track {
	if q.index < 0 || q.index >= len(q.items) {
		return nil
	}
	return &q.items[q.index]
}

func (q *queue) upcoming() []maple.Track {
	if q.current() == nil {
		return nil
	}
	return q.items[q.index+1:]
}

func (q *queue) step(by int) bool {
	next := q.index + by
	if len(q.items) == 0 {
		return false
	}
	if next < 0 || next >= len(q.items) {
		if q.loop != "all" {
			return false
		}
		next = (next%len(q.items) + len(q.items)) % len(q.items)
	}
	q.index = next
	return true
}

func (q *queue) add(tracks []maple.Track, next bool) {
	at := len(q.items)
	if next && q.current() != nil {
		at = q.index + 1
	}
	q.items = slices.Insert(slices.Clone(q.items), at, tracks...)
	if q.original != nil {
		q.original = append(q.original, tracks...)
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
		q.items, q.index = append([]maple.Track{playing}, rest...), 0
		return
	}
	if q.original != nil {
		q.items, q.original = q.original, nil
		q.index = max(0, slices.IndexFunc(q.items, func(track maple.Track) bool { return track.ID == playing.ID }))
	}
}

func (q *queue) wanted() []maple.Track {
	if q.current() == nil {
		return nil
	}
	wanted := slices.Clone(q.items[q.index:])
	if q.loop == "all" {
		wanted = append(wanted, q.items[:q.index]...)
	}
	return wanted
}
