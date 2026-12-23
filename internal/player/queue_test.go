package player

import (
	"slices"
	"strings"
	"testing"

	"github.com/Maple-Development/maple-alexa/internal/maple"
)

func tracks(ids string) []maple.Track {
	var list []maple.Track
	for id := range strings.SplitSeq(ids, "") {
		list = append(list, maple.Track{ID: id})
	}
	return list
}

func order(list []maple.Track) string {
	var ids strings.Builder
	for _, track := range list {
		ids.WriteString(track.ID)
	}
	return ids.String()
}

func queued(before, current, after string) queue {
	return fromSnapshot(maple.Snapshot{Before: tracks(before), Current: tracks(current)[0], Queue: tracks(after), Loop: "off"})
}

func check(t *testing.T, q queue, current, upcoming string) {
	t.Helper()
	got := ""
	if track := q.current(); track != nil {
		got = track.ID
	}
	if got != current || order(q.upcoming()) != upcoming {
		t.Errorf("playing %q then %q, wanted %q then %q", got, order(q.upcoming()), current, upcoming)
	}
}

func TestQueueMoves(t *testing.T) {
	q := queued("a", "b", "c")
	check(t, q, "b", "c")
	if !q.step(1) || q.step(1) {
		t.Error("should stop after the last song")
	}
	check(t, q, "c", "")
	q.setLoop("all")
	q.step(1)
	check(t, q, "a", "bc")
	q.step(-1)
	check(t, q, "c", "")
	if got := order(q.wanted()); got != "cab" {
		t.Errorf("wants %q", got)
	}
	q.setLoop("sideways")
	if q.loop != "off" {
		t.Errorf("loop is %q", q.loop)
	}
}

func TestQueueAdds(t *testing.T) {
	q := queued("a", "b", "c")
	q.add(tracks("x"), true)
	q.add(tracks("yz"), false)
	check(t, q, "b", "xcyz")
	empty := newQueue()
	empty.add(tracks("ab"), true)
	check(t, empty, "a", "b")
	if !empty.source.Edited {
		t.Error("the queue should say it was edited")
	}
}

func TestQueueShuffles(t *testing.T) {
	q := queued("ab", "c", "defgh")
	q.setShuffle(true)
	if q.current().ID != "c" || len(q.upcoming()) != 7 {
		t.Fatalf("playing %q with %d left", q.current().ID, len(q.upcoming()))
	}
	q.add(tracks("z"), false)
	q.setShuffle(false)
	check(t, q, "c", "defghz")
	all := strings.Split(order(tracksOf(q.items)), "")
	slices.Sort(all)
	if strings.Join(all, "") != "abcdefghz" {
		t.Errorf("lost songs: %v", all)
	}
	none := newQueue()
	none.setShuffle(true)
	check(t, none, "", "")
}

func TestQueueKeepsPlaceWithRepeatedSongs(t *testing.T) {
	q := queued("a", "b", "bcb")
	last := q.items[4].key
	q.moveTo(q.find(last))
	check(t, q, "b", "bc")
	if q.current().key != last {
		t.Error("moved to the wrong copy")
	}
	q.moveTo(0)
	check(t, q, "a", "bbbc")
}
