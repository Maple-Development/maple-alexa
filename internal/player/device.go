package player

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/socketio"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

const (
	askTimeout   = 15 * time.Second
	speakTimeout = 20 * time.Second
	restartAfter = 3 * time.Second
	maxQueue     = 50
	maxName      = 40
	startWait    = 15 * time.Second
	skipWait     = 6 * time.Second
	resumeWithin = 10 * time.Minute
	endGrace     = 8 * time.Second
)

var commands = []string{"seek", "volume", "shuffle", "loop", "playIndex", "playCollection", "continue", "enqueue"}

type alias struct {
	key   int64
	title string
}

type shown struct {
	id      string
	picture string
}

type Device struct {
	ID          string
	Name        string
	Host        string
	API         string
	Client      *socketio.Client
	Store       *songs.Store
	Speaker     Speaker
	Prepare     func(song songs.Song, path string)
	Artwork     Artwork
	Memory      string
	Share       bool
	ShareDenied *atomic.Bool

	mu          sync.Mutex
	queue       queue
	want        bool
	turn        int
	synced      int
	live        bool
	sounding    bool
	started     bool
	leaving     bool
	upNext      int64
	touched     time.Time
	settled     time.Time
	odd         time.Time
	lost        time.Time
	alias       alias
	quiet       time.Time
	position    time.Duration
	since       time.Time
	shown       shown
	kept        []byte
	loud        loudness
	missing     map[string]bool
	playSeq     int
	playRev     int
	playActive  bool
	playNew     bool
	playSeeking bool
	recalled    bool
	playTrack   maple.Track
	connects    int
	ownerSeq    int
	ownerID     string

	control chan struct{}
	fetch   chan struct{}
	report  chan struct{}
	volume  chan struct{}
	shareCh chan struct{}
	fetcher fetcher
}

func (d *Device) Init() {
	d.queue, d.missing = newQueue(), map[string]bool{}
	d.loud.level, d.volume = 50, make(chan struct{}, 1)
	d.control, d.fetch, d.report = make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	d.shareCh = make(chan struct{}, 1)
	if d.ShareDenied == nil {
		d.ShareDenied = &atomic.Bool{}
	}
	d.recall()
}

func (d *Device) Run(ctx context.Context) error {
	d.Client.OnConnect(d.register)
	d.Client.On("connect:command", d.command(ctx))
	d.Client.On("connect:query", d.query(ctx))
	d.Client.On("peer:incoming", d.incoming(ctx))
	d.Client.On("peer:ended", d.ended)
	d.Client.On("playbackOwnership", d.ownership)
	var workers sync.WaitGroup
	defer d.Store.Keep(d, nil)
	defer workers.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers.Go(func() { d.drive(ctx) })
	workers.Go(func() { d.reporting(ctx) })
	workers.Go(func() { d.watch(ctx) })
	workers.Go(func() { d.sendVolume(ctx) })
	workers.Go(func() { d.fetchSongs(ctx) })
	if d.Share {
		workers.Go(func() { d.sharing(ctx) })
	}
	return d.Client.Run(ctx)
}

func short(name string) string {
	size := 0
	for at, letter := range name {
		if size += utf16.RuneLen(letter); size > maxName {
			return strings.TrimSpace(name[:at])
		}
	}
	return name
}

func poke(channel chan struct{}) {
	select {
	case channel <- struct{}{}:
	default:
	}
}

func (d *Device) register(ctx context.Context) {
	asking, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	var reply maple.Reply
	err := d.Client.Ask(asking, "peer:register", maple.Registration{
		ID:           d.ID,
		Name:         short(d.Name),
		Host:         short(d.Host),
		TrackCount:   d.Store.Count(),
		Capabilities: maple.Capabilities{Control: true, Receive: true, Library: true, Commands: commands},
		Protocol:     1,
	}, &reply)
	if err != nil || !reply.OK {
		slog.Error("couldn't register with Maple", "device", d.Name, "error", err, "reason", reply.Error)
		return
	}
	slog.Info("connected to Maple", "device", d.Name)
	d.mu.Lock()
	d.connects++
	d.mu.Unlock()
	poke(d.shareCh)
	d.sendState(ctx)
	poke(d.fetch)
}

func (d *Device) now() time.Duration {
	if !d.started {
		return d.position
	}
	position := d.position + time.Since(d.since)
	if track := d.queue.current(); track != nil && track.Duration > 0 {
		position = min(position, seconds(track.Duration))
	}
	return position
}

func (d *Device) state() maple.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	state := maple.State{
		Playing: d.started,
		Shuffle: d.queue.shuffle,
		Loop:    d.queue.loop,
		Volume:  d.loud.level,
		Source:  d.queue.source,
		Queue:   []maple.Track{},
	}
	if track := d.queue.current(); track != nil {
		state.Track, state.Duration = &maple.Playing{Track: track.Track}, track.Duration
		if d.shown.id == track.ID {
			state.Track.Artwork = d.shown.picture
		}
		state.Position = min(d.now().Seconds(), max(track.Duration, 0))
		upcoming := d.queue.upcoming()
		state.Queue = append(state.Queue, upcoming[:min(len(upcoming), maxQueue)]...)
	}
	return state
}

func (d *Device) sendState(ctx context.Context) {
	if err := d.Client.Emit(ctx, "connect:state", d.state()); err != nil && ctx.Err() == nil {
		slog.Debug("couldn't send the state", "device", d.Name, "error", err)
	}
}

func (d *Device) command(ctx context.Context) socketio.Handler {
	return func(args []json.RawMessage, reply socketio.Reply) {
		var request struct {
			Command maple.Command `json:"command"`
		}
		if len(args) == 0 || json.Unmarshal(args[0], &request) != nil {
			reply(maple.Reply{Error: "That command isn't valid."})
			return
		}
		reply(d.apply(request.Command))
		d.changed()
	}
}

func (d *Device) changed() {
	d.mu.Lock()
	d.touched = time.Now()
	d.keep()
	d.mu.Unlock()
	d.updated()
}

func (d *Device) keep() {
	var ids []string
	for _, track := range d.queue.wanted() {
		ids = append(ids, track.ID)
	}
	for at := d.queue.index - 1; at >= max(0, d.queue.index-2); at-- {
		ids = append(ids[:min(len(ids), 3)], append([]string{d.queue.items[at].ID}, ids[min(len(ids), 3):]...)...)
	}
	d.Store.Keep(d, ids)
}

func (d *Device) moveTo(position time.Duration) {
	d.position, d.started = max(position, 0), false
	d.upNext, d.leaving = 0, false
	d.turn++
}

func (d *Device) pause() {
	d.position, d.started, d.want = d.now(), false, false
	d.settled = time.Now()
	d.playSeeking = false
	if d.playNew {
		d.stopPlay()
	} else if d.playActive {
		d.touchPlay()
	}
}

func (d *Device) resume() {
	d.want = d.queue.current() != nil
}

func (d *Device) skip(by int) {
	if d.queue.step(by) {
		d.moveTo(0)
		d.want = true
		d.playNew = true
		d.playSeeking = false
	} else if by > 0 {
		d.pause()
		d.position = 0
		d.stopPlay()
	} else {
		d.moveTo(0)
		if d.playActive {
			d.playSeeking = d.want
			d.touchPlay()
		}
	}
}

func seconds(value float64) time.Duration {
	return time.Duration(value * float64(time.Second))
}

func (d *Device) apply(command maple.Command) maple.Reply {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch command.Type {
	case "toggle":
		if d.want {
			d.pause()
		} else {
			d.resume()
		}
	case "play":
		d.resume()
	case "pause":
		d.pause()
	case "next":
		d.skip(1)
	case "previous":
		if d.now() > restartAfter {
			d.moveTo(0)
			if d.playActive {
				d.playSeeking = d.want
				d.touchPlay()
			}
		} else {
			d.skip(-1)
		}
	case "seek":
		d.moveTo(seconds(command.Position))
		if d.playActive {
			d.playSeeking = d.want
			d.touchPlay()
		}
	case "volume":
		d.setVolume(int(command.Volume + 0.5))
	case "shuffle":
		d.queue.setShuffle(command.Enabled)
	case "loop":
		d.queue.setLoop(command.Mode)
	case "playIndex":
		if command.Index < 0 || command.Index >= len(d.queue.upcoming()) {
			return maple.Reply{Error: "That song is no longer in the queue."}
		}
		d.queue.index += command.Index + 1
		d.moveTo(0)
		d.want = true
		d.playNew = true
	case "playCollection":
		return d.playCollection(command)
	case "continue":
		if command.Snapshot == nil {
			return maple.Reply{Error: "That queue isn't valid."}
		}
		d.queue = fromSnapshot(*command.Snapshot)
		clear(d.missing)
		d.moveTo(seconds(command.Snapshot.Position))
		d.want = command.Snapshot.Playing
		d.playNew = true
		if !d.want {
			d.stopPlay()
		}
		return maple.Reply{OK: true, Result: &maple.QueueResult{Matched: true}}
	case "enqueue":
		if len(command.Tracks) == 0 {
			return maple.Reply{Error: "There are no songs to add."}
		}
		empty := d.queue.current() == nil
		for _, track := range command.Tracks {
			delete(d.missing, track.ID)
		}
		d.queue.add(command.Tracks, command.Next)
		if empty {
			d.moveTo(0)
			d.want = true
			d.playNew = true
		}
		return maple.Reply{OK: true, Result: &maple.QueueResult{Matched: true}}
	default:
		return maple.Reply{Error: d.Name + " can't do that."}
	}
	return maple.Reply{OK: true}
}

func (d *Device) skipMissing() {
	for range d.queue.items {
		track := d.queue.current()
		if track == nil || !d.missing[track.ID] {
			return
		}
		if !d.queue.step(1) {
			break
		}
		d.moveTo(0)
		d.playNew = true
	}
	if track := d.queue.current(); track != nil && d.missing[track.ID] {
		d.want = false
		d.stopPlay()
	}
}

type attempt struct {
	turn    int
	at      time.Time
	skipped bool
	gaveUp  bool
}

func (d *Device) ending() (time.Duration, bool) {
	track := d.queue.current()
	if !d.started || track == nil || track.Duration <= 0 {
		return 0, false
	}
	left := seconds(track.Duration) - d.position - time.Since(d.since)
	if d.upNext == 0 {
		left += endGrace
	}
	return left, true
}

func (d *Device) drive(ctx context.Context) {
	last := attempt{turn: -1}
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.control:
		case <-timer.C:
		}
		d.mu.Lock()
		before, position, playing := d.queue.index, d.position, d.started
		if left, ok := d.ending(); ok && left <= 0 {
			d.finish()
			poke(d.fetch)
		}
		d.skipMissing()
		d.keep()
		d.prepare()
		song, ready := d.currentSong()
		wait := time.Hour
		if left, ok := d.ending(); ok {
			wait = max(left, 0)
		}
		if before != d.queue.index || position != d.position || playing != d.started {
			poke(d.report)
		}
		turn := d.turn
		pending := d.synced != d.turn
		play := d.want && ready && (pending || !d.sounding)
		hush := d.sounding && (!d.want || pending && !ready)
		fresh := d.live && (d.sounding || time.Since(d.quiet) < resumeWithin)
		if hush {
			d.sounding, d.quiet = false, time.Now()
			if pending && !ready {
				d.stopPlay()
			}
		}
		d.mu.Unlock()

		if hush {
			d.speak(ctx, "pause", d.Speaker.Pause)
		}
		if play {
			wait = min(wait, d.play(ctx, &last, turn, pending, fresh, song))
		}
		timer.Reset(wait)
	}
}

func (d *Device) play(ctx context.Context, last *attempt, turn int, pending, fresh bool, song songs.Song) time.Duration {
	if !pending && fresh {
		if err := d.speak(ctx, "resume", d.Speaker.Resume); err == nil || errors.Is(err, ErrByVoice) {
			d.mu.Lock()
			if d.want && d.synced == d.turn {
				d.started, d.since, d.sounding, d.settled = true, time.Now(), true, time.Now()
				if d.playActive {
					d.touchPlay()
				} else if !d.recalled {
					d.startPlay()
				}
			}
			d.mu.Unlock()
			poke(d.report)
			return 0
		}
		fresh = false
	}
	if !pending {
		d.mu.Lock()
		d.turn++
		turn = d.turn
		d.mu.Unlock()
	}
	if last.turn == turn {
		if last.gaveUp {
			return time.Hour
		}
		limit := startWait
		if last.skipped {
			limit = skipWait
		}
		if left := limit - time.Since(last.at); left > 0 {
			return left
		}
		if !last.skipped {
			slog.Warn("the speaker didn't start", "device", d.Name, "title", song.Title)
			d.mu.Lock()
			if d.turn == turn && d.synced != turn {
				d.want, d.live, d.sounding = false, false, false
				d.stopPlay()
			}
			d.mu.Unlock()
			poke(d.report)
			last.turn = -1
			return time.Hour
		}
		fresh = false
	}
	*last = attempt{turn: turn, at: time.Now(), skipped: fresh}
	if last.skipped && d.speak(ctx, "skip", d.Speaker.Skip) == nil {
		return skipWait
	}
	last.skipped = false
	err := d.speak(ctx, "start", d.Speaker.Start)
	if errors.Is(err, ErrByVoice) {
		last.gaveUp = true
		slog.Info("ready to start by voice", "device", d.Name, "title", song.Title)
		return time.Hour
	}
	return startWait
}

func (d *Device) speak(ctx context.Context, what string, say func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, speakTimeout)
	defer cancel()
	err := say(ctx)
	if err != nil && !errors.Is(err, ErrByVoice) {
		slog.Warn("couldn't "+what, "device", d.Name, "error", err)
	}
	return err
}

func (d *Device) currentSong() (songs.Song, bool) {
	track := d.queue.current()
	if track == nil {
		return songs.Song{}, false
	}
	return d.Store.Get(track.ID)
}

func (d *Device) prepare() {
	if d.Prepare == nil || d.queue.current() == nil {
		return
	}
	soon := []int{d.queue.index}
	if next, ok := d.after(d.queue.index); ok {
		soon = append(soon, next)
	}
	for _, at := range soon {
		if song, ok := d.Store.Get(d.queue.items[at].ID); ok {
			d.Prepare(song, d.Store.Path(song))
		}
	}
}
