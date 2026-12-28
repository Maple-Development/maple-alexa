package player

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Maple-Development/maple-alexa/internal/covers"
	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/socketio"
	"github.com/Maple-Development/maple-alexa/internal/songs"
	"github.com/coder/websocket"
)

var validPlaybackID = regexp.MustCompile(`^[\w-]{1,64}$`)

var tinyJPEG = []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xff, 0xd9}

type recordedEvent struct {
	name string
	body json.RawMessage
}

type coverUpload struct {
	playbackID  string
	contentType string
	auth        string
	body        []byte
}

type pretendPlayback struct {
	id           string
	owner        *websocket.Conn
	title        string
	artist       string
	album        string
	duration     *float64
	playing      bool
	position     float64
	playbackRate float64
	artwork      []byte
}

type pretendMaple struct {
	server *httptest.Server

	mu              sync.Mutex
	conns           []*websocket.Conn
	events          chan recordedEvent
	states          chan maple.State
	uploads         chan coverUpload
	denyPermission  bool
	hangStart       bool
	hangUpdate      bool
	hangRelease     chan struct{}
	uploadStatus    int
	current         *pretendPlayback
	latestID        string
	playCount       int
	emitOwnership   bool
	connectedSignal chan struct{}
}

func newPretendMaple(t *testing.T) *pretendMaple {
	t.Helper()
	m := &pretendMaple{
		events:          make(chan recordedEvent, 128),
		states:          make(chan maple.State, 128),
		uploads:         make(chan coverUpload, 32),
		hangRelease:     make(chan struct{}),
		emitOwnership:   true,
		connectedSignal: make(chan struct{}, 32),
	}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/socket.io/":
			m.handleSocket(w, r)
		case "/user/manage/me/albumArt":
			m.handleAlbumArt(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(func() {
		m.mu.Lock()
		select {
		case <-m.hangRelease:
		default:
			close(m.hangRelease)
		}
		for _, c := range m.conns {
			_ = c.CloseNow()
		}
		m.mu.Unlock()
		m.server.Close()
	})
	return m
}

func (m *pretendMaple) handleAlbumArt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	id := r.FormValue("playbackId")
	file, header, err := r.FormFile("albumArt")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	defer file.Close()
	data, _ := io.ReadAll(file)
	m.mu.Lock()
	status := m.uploadStatus
	if status == 0 {
		if m.current == nil || m.current.id != id {
			status = http.StatusConflict
		} else {
			m.current.artwork = data
			status = http.StatusOK
		}
	}
	m.mu.Unlock()
	m.uploads <- coverUpload{
		playbackID:  id,
		contentType: header.Header.Get("Content-Type"),
		auth:        r.Header.Get("Authorization"),
		body:        data,
	}
	w.WriteHeader(status)
}

func (m *pretendMaple) handleSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()

	m.mu.Lock()
	m.conns = append(m.conns, conn)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		for i, c := range m.conns {
			if c == conn {
				m.conns = append(m.conns[:i], m.conns[i+1:]...)
				break
			}
		}
		m.mu.Unlock()
	}()

	writeMsg := func(msg string) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		_ = conn.Write(ctx, websocket.MessageText, []byte(msg))
	}

	writeMsg(`0{"sid":"s","pingInterval":25000,"pingTimeout":20000}`)
	_, raw, err := conn.Read(r.Context())
	if err != nil || string(raw) != "40" {
		return
	}
	writeMsg(`40{"sid":"n"}`)
	m.mu.Lock()
	emitOwn := m.emitOwnership && !m.denyPermission
	var ownerID any
	if m.current != nil {
		ownerID = m.current.id
	}
	m.mu.Unlock()
	if emitOwn {
		data, _ := json.Marshal([]any{"playbackOwnership", map[string]any{"playbackId": ownerID}})
		writeMsg("42" + string(data))
	}

	for {
		_, msg, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		text := string(msg)
		if text == "2" {
			writeMsg("3")
			continue
		}
		if !strings.HasPrefix(text, "42") {
			continue
		}
		body := text[2:]
		ackID := -1
		end := strings.IndexFunc(body, func(r rune) bool { return r < '0' || r > '9' })
		if end > 0 {
			ackID, _ = strconv.Atoi(body[:end])
			body = body[end:]
		}
		var args []json.RawMessage
		var name string
		if json.Unmarshal([]byte(body), &args) != nil || len(args) == 0 || json.Unmarshal(args[0], &name) != nil {
			continue
		}
		var payload json.RawMessage
		if len(args) > 1 {
			payload = args[1]
		}
		reply := func(value any) {
			if ackID < 0 {
				return
			}
			data, _ := json.Marshal([]any{value})
			writeMsg("43" + strconv.Itoa(ackID) + string(data))
		}
		switch name {
		case "peer:register":
			reply(maple.Reply{OK: true})
			select {
			case m.connectedSignal <- struct{}{}:
			default:
			}
		case "connect:state":
			var state maple.State
			if json.Unmarshal(payload, &state) == nil {
				select {
				case m.states <- state:
				default:
				}
			}
		case "playbackStart", "playbackUpdate", "playbackStop":
			m.events <- recordedEvent{name: name, body: payload}
			m.handlePlayback(conn, name, payload, reply)
		}
	}
}

func (m *pretendMaple) broadcastOwnership(id any) {
	data, _ := json.Marshal([]any{"playbackOwnership", map[string]any{"playbackId": id}})
	msg := "42" + string(data)
	m.mu.Lock()
	conns := append([]*websocket.Conn(nil), m.conns...)
	m.mu.Unlock()
	for _, c := range conns {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = c.Write(ctx, websocket.MessageText, []byte(msg))
		cancel()
	}
}

func (m *pretendMaple) handlePlayback(conn *websocket.Conn, name string, payload json.RawMessage, reply func(any)) {
	m.mu.Lock()
	if m.denyPermission {
		m.mu.Unlock()
		reply(maple.Reply{OK: false, Error: "This app needs the listening:write permission."})
		return
	}
	if name == "playbackStart" && m.hangStart || name == "playbackUpdate" && m.hangUpdate {
		m.mu.Unlock()
		return
	}
	var broadcast any
	shouldBroadcast := false
	switch name {
	case "playbackStart":
		var start maple.PlaybackStart
		if err := json.Unmarshal(payload, &start); err != nil || !validPlaybackID.MatchString(start.PlaybackID) || strings.TrimSpace(start.Title) == "" {
			m.mu.Unlock()
			reply(maple.Reply{OK: false, Error: "Invalid playback data."})
			return
		}
		if start.Resume {
			if m.latestID != start.PlaybackID {
				m.mu.Unlock()
				reply(maple.Reply{OK: false, Error: "Playback is no longer current."})
				return
			}
			if m.current != nil {
				m.current.owner = conn
				m.current.playing = start.Playing
				m.current.position = start.Position
			} else {
				m.current = &pretendPlayback{
					id:           start.PlaybackID,
					owner:        conn,
					title:        start.Title,
					artist:       start.Artist,
					album:        start.Album,
					duration:     start.Duration,
					playing:      start.Playing,
					position:     start.Position,
					playbackRate: start.PlaybackRate,
				}
			}
		} else {
			m.playCount++
			m.latestID = start.PlaybackID
			m.current = &pretendPlayback{
				id:           start.PlaybackID,
				owner:        conn,
				title:        start.Title,
				artist:       start.Artist,
				album:        start.Album,
				duration:     start.Duration,
				playing:      start.Playing,
				position:     start.Position,
				playbackRate: start.PlaybackRate,
			}
		}
		broadcast, shouldBroadcast = start.PlaybackID, m.emitOwnership
		m.mu.Unlock()
		if shouldBroadcast {
			m.broadcastOwnership(broadcast)
		}
		reply(maple.Reply{OK: true})
	case "playbackUpdate":
		var update maple.PlaybackUpdate
		if err := json.Unmarshal(payload, &update); err != nil {
			m.mu.Unlock()
			reply(maple.Reply{OK: false, Error: "Invalid playback data."})
			return
		}
		if m.current == nil || m.current.owner != conn || m.current.id != update.PlaybackID {
			m.mu.Unlock()
			reply(maple.Reply{OK: false, Error: "Playback is no longer current."})
			return
		}
		m.current.playing = update.Playing
		m.current.position = update.Position
		if update.Duration != nil {
			m.current.duration = update.Duration
		}
		m.mu.Unlock()
		reply(maple.Reply{OK: true})
	case "playbackStop":
		var stop maple.PlaybackStop
		if err := json.Unmarshal(payload, &stop); err != nil {
			m.mu.Unlock()
			reply(maple.Reply{OK: false, Error: "Invalid playback data."})
			return
		}
		if m.current == nil || m.current.id != stop.PlaybackID {
			m.mu.Unlock()
			reply(maple.Reply{OK: false, Error: "Playback is no longer current."})
			return
		}
		m.current = nil
		shouldBroadcast = m.emitOwnership
		m.mu.Unlock()
		if shouldBroadcast {
			m.broadcastOwnership(nil)
		}
		reply(maple.Reply{OK: true})
	}
}

func (m *pretendMaple) expireLease() {
	m.mu.Lock()
	m.current = nil
	emit := m.emitOwnership
	m.mu.Unlock()
	if emit {
		m.broadcastOwnership(nil)
	}
}

func (m *pretendMaple) takeOver(id, title string) {
	m.mu.Lock()
	m.playCount++
	m.latestID = id
	m.current = &pretendPlayback{id: id, title: title, playing: true}
	emit := m.emitOwnership
	m.mu.Unlock()
	if emit {
		m.broadcastOwnership(id)
	}
}

func (m *pretendMaple) dropConnections() {
	m.mu.Lock()
	conns := append([]*websocket.Conn(nil), m.conns...)
	m.mu.Unlock()
	for _, c := range conns {
		_ = c.CloseNow()
	}
}

func (m *pretendMaple) nextEvent(t *testing.T, wait time.Duration) recordedEvent {
	t.Helper()
	select {
	case ev := <-m.events:
		return ev
	case <-time.After(wait):
		t.Fatal("timed out waiting for playback event")
		return recordedEvent{}
	}
}

func (m *pretendMaple) noEvent(t *testing.T, wait time.Duration) {
	t.Helper()
	select {
	case ev := <-m.events:
		t.Fatalf("unexpected playback event %s: %s", ev.name, ev.body)
	case <-time.After(wait):
	}
}

func decodeStart(t *testing.T, ev recordedEvent) maple.PlaybackStart {
	t.Helper()
	if ev.name != "playbackStart" {
		t.Fatalf("got %s (%s), wanted playbackStart", ev.name, ev.body)
	}
	var start maple.PlaybackStart
	if err := json.Unmarshal(ev.body, &start); err != nil {
		t.Fatal(err)
	}
	return start
}

func decodeUpdate(t *testing.T, ev recordedEvent) maple.PlaybackUpdate {
	t.Helper()
	if ev.name != "playbackUpdate" {
		t.Fatalf("got %s (%s), wanted playbackUpdate", ev.name, ev.body)
	}
	var update maple.PlaybackUpdate
	if err := json.Unmarshal(ev.body, &update); err != nil {
		t.Fatal(err)
	}
	return update
}

func decodeStop(t *testing.T, ev recordedEvent) maple.PlaybackStop {
	t.Helper()
	if ev.name != "playbackStop" {
		t.Fatalf("got %s (%s), wanted playbackStop", ev.name, ev.body)
	}
	var stop maple.PlaybackStop
	if err := json.Unmarshal(ev.body, &stop); err != nil {
		t.Fatal(err)
	}
	return stop
}

type stubArtwork struct {
	get func(ctx context.Context, id string, size covers.Size) ([]byte, error)
}

func (s stubArtwork) Arrived() {}

func (s stubArtwork) Get(ctx context.Context, id string, size covers.Size) ([]byte, error) {
	return s.get(ctx, id, size)
}

type shareRig struct {
	*Device
	t       *testing.T
	speaker *fakeSpeaker
}

func newShareRig(t *testing.T, server *pretendMaple, name string, shared bool, denied *atomic.Bool, art Artwork, memory string) *shareRig {
	t.Helper()
	store, err := songs.Open(t.TempDir(), 10000)
	if err != nil {
		t.Fatal(err)
	}
	client, err := socketio.New(server.server.URL, maple.PersonalToken("maple_test"))
	if err != nil {
		t.Fatal(err)
	}
	speaker := &fakeSpeaker{refuse: map[string]error{}}
	d := &Device{
		ID:          newPlaybackID(),
		Name:        name,
		Host:        "Pi",
		API:         server.server.URL,
		Client:      client,
		Store:       store,
		Speaker:     speaker,
		Artwork:     art,
		Memory:      memory,
		Share:       shared,
		ShareDenied: denied,
	}
	speaker.echo = d
	d.Init()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		_ = d.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-server.connectedSignal:
	case <-time.After(3 * time.Second):
		t.Fatal("device never connected to pretend Maple")
	}
	return &shareRig{Device: d, t: t, speaker: speaker}
}

func (r *shareRig) saveTracks(tracks ...maple.Track) {
	r.t.Helper()
	for _, track := range tracks {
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
}

func (r *shareRig) send(command maple.Command) {
	r.t.Helper()
	r.apply(command)
	r.changed()
}

func fullSong(name, artist, album string, duration float64) maple.Track {
	return maple.Track{
		ID:       fmt.Sprintf("00000000-0000-4000-8000-%012x", name[0]),
		Title:    name,
		Artist:   artist,
		Album:    album,
		Duration: duration,
	}
}

func TestShareStartQueuedLoadingRememberedAndRepeat(t *testing.T) {
	server := newPretendMaple(t)
	a := fullSong("Alpha", "Artist A", "Album A", 120)
	b := fullSong("Beta", "Artist B", "Album B", 90)
	r := newShareRig(t, server, "Living Room", true, nil, nil, "")
	r.saveTracks(a, b)

	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Queue: []maple.Track{b}, Position: 10, Playing: false, Loop: "off"}})
	server.noEvent(t, 100*time.Millisecond)

	r.speaker.deaf = true
	r.send(maple.Command{Type: "play"})
	server.noEvent(t, 100*time.Millisecond)

	r.speaker.deaf = false
	r.speaker.hear(r.Begin())
	start1 := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if !validPlaybackID.MatchString(start1.PlaybackID) || start1.Title != "Alpha" || start1.Artist != "Artist A" || start1.Album != "Album A" {
		t.Fatalf("bad start: %+v", start1)
	}
	if start1.Duration == nil || *start1.Duration != 120 || !start1.Playing || start1.Position < 9 || start1.Position > 12 || start1.Resume {
		t.Fatalf("unexpected start fields: %+v", start1)
	}

	r.send(maple.Command{Type: "loop", Mode: "one"})
	r.mu.Lock()
	r.position = 115 * time.Second
	r.since = time.Now()
	r.mu.Unlock()
	r.speaker.hear(r.Following(r.speaker.key))
	r.mu.Lock()
	r.finish()
	r.mu.Unlock()
	start2 := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if start2.PlaybackID == start1.PlaybackID || start2.Title != "Alpha" || start2.Resume {
		t.Fatalf("repeat should be a new play: first=%+v second=%+v", start1, start2)
	}

	r.send(maple.Command{Type: "loop", Mode: "off"})
	r.mu.Lock()
	r.upNext = 0
	r.finish()
	r.mu.Unlock()
	stop := decodeStop(t, server.nextEvent(t, 2*time.Second))
	if stop.PlaybackID != start2.PlaybackID {
		t.Fatalf("stop id %q != %q", stop.PlaybackID, start2.PlaybackID)
	}

	r.send(maple.Command{Type: "play"})
	start3 := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if start3.PlaybackID == start2.PlaybackID || start3.Resume {
		t.Fatalf("restarted after end should be a new play: %+v", start3)
	}

	memFile := filepath.Join(t.TempDir(), "queue.json")
	saved, _ := json.Marshal(memory{
		Items:    []savedEntry{{Track: a, Key: 1}},
		Index:    0,
		Loop:     "off",
		Position: 20,
		Since:    time.Now().Add(-5 * time.Second),
	})
	if err := os.WriteFile(memFile, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	server2 := newPretendMaple(t)
	newShareRig(t, server2, "Bedroom", true, nil, nil, memFile)
	server2.noEvent(t, 150*time.Millisecond)
}

func TestSharePauseResumeSeekHeartbeatAndSpeakerDrift(t *testing.T) {
	oldEvery := shareEvery
	shareEvery = 80 * time.Millisecond
	t.Cleanup(func() { shareEvery = oldEvery })

	server := newPretendMaple(t)
	a := fullSong("Alpha", "Artist A", "Album A", 200)
	r := newShareRig(t, server, "Kitchen", true, nil, nil, "")
	r.saveTracks(a)

	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Position: 10, Playing: true, Loop: "off"}})
	start := decodeStart(t, server.nextEvent(t, 2*time.Second))

	hb := decodeUpdate(t, server.nextEvent(t, 500*time.Millisecond))
	if hb.PlaybackID != start.PlaybackID || !hb.Playing {
		t.Fatalf("bad heartbeat: %+v", hb)
	}

	r.send(maple.Command{Type: "pause"})
	paused := decodeUpdate(t, server.nextEvent(t, 2*time.Second))
	if paused.PlaybackID != start.PlaybackID || paused.Playing {
		t.Fatalf("bad pause update: %+v", paused)
	}
	server.noEvent(t, 200*time.Millisecond)

	r.send(maple.Command{Type: "play"})
	resumed := decodeUpdate(t, server.nextEvent(t, 2*time.Second))
	if resumed.PlaybackID != start.PlaybackID || !resumed.Playing {
		t.Fatalf("bad resume update: %+v", resumed)
	}

	r.send(maple.Command{Type: "seek", Position: 75})
	seeked := decodeUpdate(t, server.nextEvent(t, 2*time.Second))
	if seeked.PlaybackID != start.PlaybackID || !seeked.Playing || math.Abs(seeked.Position-75) > 2 {
		t.Fatalf("bad seek update: %+v", seeked)
	}

	r.mu.Lock()
	r.settled = time.Now().Add(-time.Minute)
	r.mu.Unlock()
	r.Observe(State{Playing: true, Title: "Alpha", Position: 76 * time.Second, Volume: -1})
	r.Observe(State{Playing: true, Title: "Alpha", Position: 110 * time.Second, Volume: -1})
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-server.events:
			if ev.name == "playbackStart" {
				t.Fatalf("speaker correction caused a new play: %s", ev.body)
			}
			upd := decodeUpdate(t, ev)
			if upd.PlaybackID == start.PlaybackID && math.Abs(upd.Position-110) <= 2 {
				return
			}
		case <-deadline:
			t.Fatal("never got speaker position update")
		}
	}
}

func TestShareTransitionsAndStops(t *testing.T) {
	server := newPretendMaple(t)
	a := fullSong("Alpha", "Artist A", "Album A", 120)
	b := fullSong("Beta", "Artist B", "Album B", 120)
	c := fullSong("Gamma", "Artist C", "Album C", 120)
	r := newShareRig(t, server, "Office", true, nil, nil, "")
	r.saveTracks(a, b, c)

	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Queue: []maple.Track{b, c}, Position: 0, Playing: true, Loop: "off"}})
	startA := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if startA.Title != "Alpha" {
		t.Fatalf("got %q", startA.Title)
	}

	r.send(maple.Command{Type: "next"})
	startB := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if startB.Title != "Beta" || startB.PlaybackID == startA.PlaybackID {
		t.Fatalf("next gave %+v", startB)
	}

	r.send(maple.Command{Type: "previous"})
	startBack := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if startBack.Title != "Alpha" || startBack.PlaybackID == startB.PlaybackID {
		t.Fatalf("previous gave %+v", startBack)
	}

	r.mu.Lock()
	r.position = 115 * time.Second
	r.since = time.Now()
	r.mu.Unlock()
	r.speaker.hear(r.Following(r.speaker.key))
	r.mu.Lock()
	r.finish()
	r.mu.Unlock()
	startAuto := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if startAuto.Title != "Beta" || startAuto.PlaybackID == startBack.PlaybackID {
		t.Fatalf("auto advance gave %+v", startAuto)
	}

	r.mu.Lock()
	r.settled = time.Now().Add(-time.Minute)
	r.odd = time.Now().Add(-time.Minute)
	r.mu.Unlock()
	r.Observe(State{Playing: true, Title: "The News", Position: 5 * time.Second, Volume: -1})
	stopOther := decodeStop(t, server.nextEvent(t, 2*time.Second))
	if stopOther.PlaybackID != startAuto.PlaybackID {
		t.Fatalf("switch stop gave %+v", stopOther)
	}

	r.send(maple.Command{Type: "playIndex", Index: 0})
	startC := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if startC.Title != "Gamma" {
		t.Fatalf("playIndex gave %+v", startC)
	}

	r.send(maple.Command{Type: "next"})
	stopEnd := decodeStop(t, server.nextEvent(t, 2*time.Second))
	if stopEnd.PlaybackID != startC.PlaybackID {
		t.Fatalf("end of queue stop gave %+v", stopEnd)
	}
}

func TestSharePausedLeaseExpiryAndResume(t *testing.T) {
	oldEvery, oldLease := shareEvery, pauseLease
	shareEvery = 60 * time.Millisecond
	pauseLease = 120 * time.Millisecond
	t.Cleanup(func() {
		shareEvery = oldEvery
		pauseLease = oldLease
	})

	server := newPretendMaple(t)
	a := fullSong("Alpha", "Artist A", "Album A", 200)
	r := newShareRig(t, server, "Den", true, nil, nil, "")
	r.saveTracks(a)

	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Position: 30, Playing: true, Loop: "off"}})
	start := decodeStart(t, server.nextEvent(t, 2*time.Second))

	r.send(maple.Command{Type: "pause"})
	paused := decodeUpdate(t, server.nextEvent(t, 2*time.Second))
	if paused.Playing {
		t.Fatalf("expected paused: %+v", paused)
	}

	server.noEvent(t, 160*time.Millisecond)
	server.expireLease()

	r.send(maple.Command{Type: "play"})
	resumed := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if resumed.PlaybackID != start.PlaybackID || !resumed.Resume || !resumed.Playing {
		t.Fatalf("expected resume with same id: %+v", resumed)
	}
	server.mu.Lock()
	plays := server.playCount
	server.mu.Unlock()
	if plays != 1 {
		t.Fatalf("resuming after pause lease counted %d plays, wanted 1", plays)
	}

	r.send(maple.Command{Type: "pause"})
	_ = decodeUpdate(t, server.nextEvent(t, 2*time.Second))
	server.takeOver("browser-play", "Other Song")
	time.Sleep(150 * time.Millisecond)

	r.mu.Lock()
	r.quiet = time.Now().Add(-time.Hour)
	r.mu.Unlock()
	r.send(maple.Command{Type: "play"})
	reclaimed := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if reclaimed.Resume {
		reclaimed = decodeStart(t, server.nextEvent(t, 2*time.Second))
	}
	if reclaimed.PlaybackID == start.PlaybackID || reclaimed.Resume || !reclaimed.Playing {
		t.Fatalf("expected fresh start after another device played during long pause: %+v", reclaimed)
	}
}

func TestShareCoverUploadAndCancellation(t *testing.T) {
	server := newPretendMaple(t)
	a := fullSong("Alpha", "Artist A", "Album A", 120)
	b := fullSong("Beta", "Artist B", "Album B", 120)
	c := fullSong("Gamma", "Artist C", "Album C", 120)

	unblockB := make(chan struct{})
	bStarted := make(chan struct{}, 1)
	art := stubArtwork{get: func(ctx context.Context, id string, size covers.Size) ([]byte, error) {
		switch id {
		case a.ID:
			return tinyJPEG, nil
		case b.ID:
			select {
			case bStarted <- struct{}{}:
			default:
			}
			select {
			case <-unblockB:
				return tinyJPEG, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			return nil, nil
		}
	}}
	r := newShareRig(t, server, "Studio", true, nil, art, "")
	r.saveTracks(a, b, c)

	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Queue: []maple.Track{b, c}, Position: 0, Playing: true, Loop: "off"}})
	startA := decodeStart(t, server.nextEvent(t, 2*time.Second))
	select {
	case up := <-server.uploads:
		if up.playbackID != startA.PlaybackID || up.contentType != "image/jpeg" || up.auth != "Bearer maple_test" || !bytes.Equal(up.body, tinyJPEG) {
			t.Fatalf("unexpected upload: %+v", up)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing cover upload for Alpha")
	}

	r.send(maple.Command{Type: "next"})
	_ = decodeStart(t, server.nextEvent(t, 2*time.Second))
	select {
	case <-bStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("cover fetch for Beta never started")
	}
	r.send(maple.Command{Type: "next"})
	startC := decodeStart(t, server.nextEvent(t, 2*time.Second))
	close(unblockB)
	select {
	case up := <-server.uploads:
		t.Fatalf("uploaded stale or missing cover: %+v", up)
	case <-time.After(120 * time.Millisecond):
	}

	r.send(maple.Command{Type: "pause"})
	upd := decodeUpdate(t, server.nextEvent(t, 2*time.Second))
	if upd.PlaybackID != startC.PlaybackID || upd.Playing {
		t.Fatalf("sharing broke after missing cover: %+v", upd)
	}

	server.mu.Lock()
	server.uploadStatus = http.StatusInternalServerError
	server.mu.Unlock()
	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Position: 0, Playing: true, Loop: "off"}})
	startFail := decodeStart(t, server.nextEvent(t, 2*time.Second))
	select {
	case <-server.uploads:
	case <-time.After(2 * time.Second):
		t.Fatal("expected failed upload attempt")
	}
	r.send(maple.Command{Type: "pause"})
	updFail := decodeUpdate(t, server.nextEvent(t, 2*time.Second))
	if updFail.PlaybackID != startFail.PlaybackID || updFail.Playing {
		t.Fatalf("failed upload broke sharing: %+v", updFail)
	}
}

func TestShareYieldsWithoutFighting(t *testing.T) {
	oldEvery := shareEvery
	shareEvery = 60 * time.Millisecond
	t.Cleanup(func() { shareEvery = oldEvery })

	server := newPretendMaple(t)
	server.emitOwnership = false
	a := fullSong("Alpha", "Artist A", "Album A", 200)
	b := fullSong("Beta", "Artist B", "Album B", 200)

	r := newShareRig(t, server, "Echo 1", true, nil, nil, "")
	r.saveTracks(a, b)

	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Queue: []maple.Track{b}, Position: 0, Playing: true, Loop: "off"}})
	startA := decodeStart(t, server.nextEvent(t, 2*time.Second))

	server.takeOver("browser-1", "Browser Song")
	lost := decodeUpdate(t, server.nextEvent(t, 500*time.Millisecond))
	if lost.PlaybackID != startA.PlaybackID {
		t.Fatalf("unexpected update: %+v", lost)
	}

	server.noEvent(t, 200*time.Millisecond)
	r.send(maple.Command{Type: "seek", Position: 50})
	server.noEvent(t, 120*time.Millisecond)

	r.send(maple.Command{Type: "next"})
	startB := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if startB.Title != "Beta" || startB.Resume {
		t.Fatalf("next song should start fresh: %+v", startB)
	}
}

func TestShareReconnectsWithResumeAndLeavesTakeoverAlone(t *testing.T) {
	server := newPretendMaple(t)
	a := fullSong("Alpha", "Artist A", "Album A", 200)
	b := fullSong("Beta", "Artist B", "Album B", 200)
	r := newShareRig(t, server, "Kitchen", true, nil, nil, "")
	r.saveTracks(a, b)

	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Queue: []maple.Track{b}, Position: 10, Playing: true, Loop: "off"}})
	startA := decodeStart(t, server.nextEvent(t, 2*time.Second))

	server.dropConnections()
	select {
	case <-server.connectedSignal:
	case <-time.After(3 * time.Second):
		t.Fatal("device never reconnected")
	}
	resumed := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if resumed.PlaybackID != startA.PlaybackID || !resumed.Resume {
		t.Fatalf("expected resume after reconnect: %+v", resumed)
	}
	server.mu.Lock()
	plays := server.playCount
	server.mu.Unlock()
	if plays != 1 {
		t.Fatalf("reconnect counted %d plays, wanted 1", plays)
	}

	server.emitOwnership = false
	server.dropConnections()
	server.takeOver("other-echo", "Other")
	select {
	case <-server.connectedSignal:
	case <-time.After(3 * time.Second):
		t.Fatal("device never reconnected second time")
	}
	attempted := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if attempted.PlaybackID != startA.PlaybackID || !attempted.Resume {
		t.Fatalf("expected resume check on reconnect: %+v", attempted)
	}
	server.noEvent(t, 150*time.Millisecond)
	server.mu.Lock()
	owner := server.current.id
	server.mu.Unlock()
	if owner != "other-echo" {
		t.Fatalf("overwrote takeover: owner=%q", owner)
	}
}

func TestShareSurvivesLostReplies(t *testing.T) {
	oldEvery, oldTimeout := shareEvery, shareTimeout
	shareEvery, shareTimeout = 60*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { shareEvery, shareTimeout = oldEvery, oldTimeout })

	hang := func(server *pretendMaple, start, update bool) {
		server.mu.Lock()
		server.hangStart, server.hangUpdate = start, update
		server.mu.Unlock()
	}
	begin := func(t *testing.T, server *pretendMaple) *shareRig {
		r := newShareRig(t, server, "Kitchen", true, nil, nil, "")
		a := fullSong("Alpha", "Artist A", "Album A", 200)
		r.saveTracks(a)
		r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Playing: true, Loop: "off"}})
		return r
	}
	playing := func(t *testing.T, server *pretendMaple, want bool, plays int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			server.mu.Lock()
			ok := server.current != nil && server.current.playing == want && server.playCount == plays
			server.mu.Unlock()
			if ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("Maple never heard playing=%v with %d plays", want, plays)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	updated := func(t *testing.T, server *pretendMaple) {
		t.Helper()
		for {
			if server.nextEvent(t, 3*time.Second).name == "playbackUpdate" {
				return
			}
		}
	}

	t.Run("update", func(t *testing.T) {
		server := newPretendMaple(t)
		begin(t, server)
		playing(t, server, true, 1)
		hang(server, false, true)
		updated(t, server)
		hang(server, false, false)
		for {
			event := server.nextEvent(t, 3*time.Second)
			if event.name == "playbackStart" && decodeStart(t, event).Resume {
				break
			}
		}
		updated(t, server)
		playing(t, server, true, 1)
	})

	t.Run("start", func(t *testing.T) {
		server := newPretendMaple(t)
		hang(server, true, false)
		begin(t, server)
		decodeStart(t, server.nextEvent(t, 3*time.Second))
		hang(server, false, false)
		playing(t, server, true, 1)
	})

	t.Run("pause", func(t *testing.T) {
		server := newPretendMaple(t)
		r := begin(t, server)
		playing(t, server, true, 1)
		hang(server, true, true)
		updated(t, server)
		r.send(maple.Command{Type: "pause"})
		time.Sleep(2 * shareTimeout)
		hang(server, false, false)
		playing(t, server, false, 1)
	})
}

type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, record slog.Record) error {
	c.mu.Lock()
	c.lines = append(c.lines, record.Message)
	c.mu.Unlock()
	return nil
}

func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

func TestShareMissingPermissionLogsOnceAndKeepsWorking(t *testing.T) {
	capture := &logCapture{}
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })

	server := newPretendMaple(t)
	server.denyPermission = true
	a := fullSong("Alpha", "Artist A", "Album A", 120)
	b := fullSong("Beta", "Artist B", "Album B", 120)

	denied := &atomic.Bool{}
	echo1 := newShareRig(t, server, "Echo 1", true, denied, nil, "")
	echo2 := newShareRig(t, server, "Echo 2", true, denied, nil, "")
	echo1.saveTracks(a, b)
	echo2.saveTracks(a, b)

	echo1.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Queue: []maple.Track{b}, Position: 0, Playing: true, Loop: "off"}})
	_ = decodeStart(t, server.nextEvent(t, 2*time.Second))

	deadline := time.Now().Add(2 * time.Second)
	for !denied.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !denied.Load() {
		t.Fatal("permission denial was not recorded")
	}

	echo1.send(maple.Command{Type: "next"})
	echo2.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Position: 0, Playing: true, Loop: "off"}})
	server.noEvent(t, 150*time.Millisecond)

	if state := echo1.state(); state.Track == nil || state.Track.Title != "Beta" || !state.Playing {
		t.Fatalf("playback broke without permission: %+v", state)
	}
	if state := echo2.state(); state.Track == nil || state.Track.Title != "Alpha" || !state.Playing {
		t.Fatalf("echo2 playback broke without permission: %+v", state)
	}

	capture.mu.Lock()
	var matches []string
	for _, line := range capture.lines {
		if strings.Contains(line, "listening:write") && strings.Contains(line, "https://play.maple.music/developers") {
			matches = append(matches, line)
		}
	}
	capture.mu.Unlock()
	if len(matches) != 1 {
		t.Fatalf("logged %d permission warnings (%v), wanted 1", len(matches), matches)
	}

	server.mu.Lock()
	server.denyPermission = false
	server.mu.Unlock()
	restarted := newShareRig(t, server, "Echo 1", true, &atomic.Bool{}, nil, "")
	restarted.saveTracks(a)
	restarted.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Position: 0, Playing: true, Loop: "off"}})
	afterRestart := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if afterRestart.Title != "Alpha" {
		t.Fatalf("sharing didn't work after restart: %+v", afterRestart)
	}
}

func TestShareNeverBlocksPlaybackOrConnectState(t *testing.T) {
	server := newPretendMaple(t)
	server.hangStart = true
	a := fullSong("Alpha", "Artist A", "Album A", 120)
	b := fullSong("Beta", "Artist B", "Album B", 120)
	r := newShareRig(t, server, "Living Room", true, nil, nil, "")
	r.saveTracks(a, b)

	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Queue: []maple.Track{b}, Position: 0, Playing: true, Loop: "off"}})
	_ = decodeStart(t, server.nextEvent(t, 2*time.Second))

	r.send(maple.Command{Type: "pause"})
	r.send(maple.Command{Type: "play"})
	r.send(maple.Command{Type: "next"})

	deadline := time.After(2 * time.Second)
	for {
		select {
		case st := <-server.states:
			if st.Track != nil && st.Track.Title == "Beta" && st.Playing {
				return
			}
		case <-deadline:
			t.Fatal("connect:state or playback was blocked while playbackStart hung")
		}
	}
}

func TestShareSanitizesFieldsForValidation(t *testing.T) {
	d := &Device{}
	longASCII := strings.Repeat("a", 600)
	longEmoji := strings.Repeat("🎵", 300)

	p1 := d.startPayload(newPlaybackID(), maple.Track{
		Title:    "   ",
		Artist:   "  " + longASCII + "  ",
		Album:    longEmoji,
		Duration: 0,
	}, true, -10, false)
	if !validPlaybackID.MatchString(p1.PlaybackID) {
		t.Errorf("invalid playbackId: %q", p1.PlaybackID)
	}
	if p1.Title != fallbackTitle {
		t.Errorf("empty title became %q", p1.Title)
	}
	if len(utf16.Encode([]rune(p1.Artist))) != maxShareText {
		t.Errorf("artist utf16 len = %d", len(utf16.Encode([]rune(p1.Artist))))
	}
	if !utf8.ValidString(p1.Album) || len(utf16.Encode([]rune(p1.Album))) > maxShareText {
		t.Errorf("album invalid or too long: utf16=%d", len(utf16.Encode([]rune(p1.Album))))
	}
	if p1.Duration != nil {
		t.Errorf("zero duration should be nil, got %v", *p1.Duration)
	}
	if p1.Position != 0 {
		t.Errorf("negative position became %v", p1.Position)
	}

	p2 := d.startPayload(newPlaybackID(), maple.Track{
		Title:    "  " + longEmoji + "  ",
		Duration: 100000,
	}, true, 99999, false)
	if len(utf16.Encode([]rune(p2.Title))) > maxShareText || p2.Title == "" {
		t.Errorf("emoji title invalid: utf16=%d", len(utf16.Encode([]rune(p2.Title))))
	}
	if p2.Duration == nil || *p2.Duration != maxPlaybackSeconds {
		t.Errorf("huge duration became %v", p2.Duration)
	}
	if p2.Position != maxPlaybackSeconds {
		t.Errorf("huge position became %v", p2.Position)
	}

	p3 := d.updatePayload(newPlaybackID(), maple.Track{Duration: math.NaN()}, true, math.Inf(1))
	if p3.Duration != nil || p3.Position != 0 {
		t.Errorf("NaN/Inf not sanitized: %+v", p3)
	}
}

func TestShareDisabledStillPlaysAndControls(t *testing.T) {
	server := newPretendMaple(t)
	a := fullSong("Alpha", "Artist A", "Album A", 120)
	b := fullSong("Beta", "Artist B", "Album B", 120)
	r := newShareRig(t, server, "Garage", false, nil, nil, "")
	r.saveTracks(a, b)

	r.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Queue: []maple.Track{b}, Position: 0, Playing: true, Loop: "off"}})
	r.send(maple.Command{Type: "next"})

	deadline := time.After(2 * time.Second)
	for {
		select {
		case st := <-server.states:
			if st.Track != nil && st.Track.Title == "Beta" && st.Playing {
				server.noEvent(t, 120*time.Millisecond)
				return
			}
		case <-deadline:
			t.Fatal("non-shared echo did not play or report connect:state")
		}
	}
}

func TestTwoEchosDoNotFight(t *testing.T) {
	oldEvery := shareEvery
	shareEvery = 60 * time.Millisecond
	t.Cleanup(func() { shareEvery = oldEvery })

	server := newPretendMaple(t)
	a := fullSong("Alpha", "Artist A", "Album A", 200)
	b := fullSong("Beta", "Artist B", "Album B", 200)
	echo1 := newShareRig(t, server, "Living Room", true, nil, nil, "")
	echo2 := newShareRig(t, server, "Kitchen", true, nil, nil, "")
	echo1.saveTracks(a, b)
	echo2.saveTracks(a, b)

	echo1.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: a, Queue: []maple.Track{b}, Position: 0, Playing: true, Loop: "off"}})
	start1 := decodeStart(t, server.nextEvent(t, 2*time.Second))

	echo2.send(maple.Command{Type: "continue", Snapshot: &maple.Snapshot{Current: b, Position: 0, Playing: true, Loop: "off"}})
	start2 := decodeStart(t, server.nextEvent(t, 2*time.Second))
	if start2.PlaybackID == start1.PlaybackID || start2.Title != "Beta" {
		t.Fatalf("echo2 start: %+v", start2)
	}

	deadline := time.After(250 * time.Millisecond)
	gotUpdate2 := false
	for !gotUpdate2 {
		select {
		case ev := <-server.events:
			if ev.name == "playbackStart" {
				t.Fatalf("unexpected playbackStart while echo2 owns playback: %s", ev.body)
			}
			if ev.name == "playbackUpdate" {
				upd := decodeUpdate(t, ev)
				if upd.PlaybackID == start2.PlaybackID {
					gotUpdate2 = true
				}
			}
		case <-deadline:
			t.Fatal("echo2 never sent heartbeat update")
		}
	}

	server.mu.Lock()
	owner := server.current.id
	server.mu.Unlock()
	if owner != start2.PlaybackID {
		t.Fatalf("owner became %q, wanted %q", owner, start2.PlaybackID)
	}
}
