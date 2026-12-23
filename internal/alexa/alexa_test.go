package alexa

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"image/png"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/player"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

const (
	songID  = "00000000-0000-4000-8000-000000000001"
	chainAt = "https://s3.amazonaws.com/echo.api/cert.pem"
)

type amazon struct {
	key   *rsa.PrivateKey
	chain []byte
	roots *x509.CertPool
}

func newAmazon(t *testing.T, name string, expires time.Duration) amazon {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "root"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(48 * time.Hour), KeyUsage: x509.KeyUsageCertSign,
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: []string{name},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().Add(expires),
	}
	rootData, _ := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	leafData, err := x509.CreateCertificate(rand.Reader, leaf, root, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	parsed, _ := x509.ParseCertificate(rootData)
	roots.AddCert(parsed)
	return amazon{key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafData}), roots}
}

func (a amazon) verifier() *verifier {
	return &verifier{roots: a.roots, fetch: func(context.Context, string) ([]byte, error) { return a.chain, nil }}
}

func (a amazon) header(body string) http.Header {
	sum := sha256.Sum256([]byte(body))
	signature, _ := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	header := http.Header{}
	header.Set("SignatureCertChainUrl", chainAt)
	header.Set("Signature-256", base64.StdEncoding.EncodeToString(signature))
	return header
}

func TestVerify(t *testing.T) {
	real := newAmazon(t, certName, time.Hour)
	check := func(v *verifier, header http.Header, body string) error {
		return v.verify(t.Context(), header, []byte(body))
	}
	if err := check(real.verifier(), real.header("hello"), "hello"); err != nil {
		t.Error(err)
	}
	unsigned := real.header("hello")
	unsigned.Del("Signature-256")
	elsewhere := real.header("hello")
	elsewhere.Set("SignatureCertChainUrl", "https://evil.example/echo.api/cert.pem")
	other, old := newAmazon(t, "evil.example", time.Hour), newAmazon(t, certName, -time.Hour)
	untrusted := real.verifier()
	untrusted.roots = other.roots
	for name, err := range map[string]error{
		"changed body":  check(real.verifier(), real.header("hello"), "goodbye"),
		"no signature":  check(real.verifier(), unsigned, "hello"),
		"other address": check(real.verifier(), elsewhere, "hello"),
		"other name":    check(other.verifier(), other.header("hello"), "hello"),
		"expired":       check(old.verifier(), old.header("hello"), "hello"),
		"other root":    check(untrusted, real.header("hello"), "hello"),
	} {
		if err == nil {
			t.Error("accepted:", name)
		}
	}
	for _, address := range []string{
		"http://s3.amazonaws.com/echo.api/a.pem", "https://s3.amazonaws.com:444/echo.api/a.pem",
		"https://s3.amazonaws.com/other/a.pem", "https://s3.amazonaws.com/echo.api/../other/a.pem", "",
	} {
		if _, err := certAddress(address); err == nil {
			t.Error("accepted", address)
		}
	}
	if _, err := certAddress("https://S3.amazonaws.com:443/echo.api/../echo.api/a.pem"); err != nil {
		t.Error(err)
	}
}

type fakePlayer struct {
	calls   []string
	waiting time.Time
	empty   bool
}

func (p *fakePlayer) answer(call, key string) (player.Item, bool) {
	p.calls = append(p.calls, call)
	track := maple.Track{ID: songID, Title: "Night Drive", Artist: "Paper Lanterns", Album: "Glow", Duration: 1.5}
	return player.Item{Key: key, Track: track, Offset: 1500 * time.Millisecond, Next: true}, !p.empty
}

func (p *fakePlayer) Waiting() (time.Time, bool)               { return p.waiting, !p.empty }
func (p *fakePlayer) Begin() (player.Item, bool)               { return p.answer("begin", "10") }
func (p *fakePlayer) Following(key string) (player.Item, bool) { return p.answer("after "+key, "11") }
func (p *fakePlayer) Preceding(key string) (player.Item, bool) { return p.answer("before "+key, "9") }
func (p *fakePlayer) Jump(key string) (player.Item, bool)      { return p.answer("jump "+key, key) }
func (p *fakePlayer) Item(key string) (player.Item, bool)      { return p.answer("item "+key, key) }
func (p *fakePlayer) Modes() (bool, string)                    { return true, "one" }
func (p *fakePlayer) SetLoop(mode string)                      { p.calls = append(p.calls, "loop "+mode) }
func (p *fakePlayer) Fetched(key string)                       { p.calls = append(p.calls, "fetched "+key) }

func (p *fakePlayer) SetShuffle(on bool) {
	p.calls = append(p.calls, map[bool]string{true: "shuffle on", false: "shuffle off"}[on])
}

func (p *fakePlayer) View() []player.Item {
	item, _ := p.answer("view", "10")
	return []player.Item{item, item}
}

type answer struct {
	Header  struct{ Namespace, Name, PayloadVersion string }
	Payload struct {
		Type           string
		IsFinished     bool `json:"isQueueFinished"`
		Content        struct{ ID string }
		Item           *sentItem
		Items          []sentItem
		PlaybackMethod struct{ FirstItem sentItem }
	}
}

type sentItem struct {
	ID                     string
	DurationInMilliseconds int
	Stream                 struct {
		URI                  string
		OffsetInMilliseconds int
	}
}

func newServer(t *testing.T, ffmpeg string) (*Server, *fakePlayer, *fakePlayer) {
	t.Helper()
	folder := t.TempDir()
	store, err := songs.Open(filepath.Join(folder, "songs"), 100<<20)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := LoadSecret(filepath.Join(folder, "alexa.json"))
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := LoadSecret(filepath.Join(folder, "alexa.json")); again.Path != secret.Path {
		t.Error("the secret changed")
	}
	converter := &Converter{FFmpeg: ffmpeg, Folder: filepath.Join(folder, "converted")}
	if ffmpeg != "" {
		if err := converter.Open(); err != nil {
			t.Fatal(err)
		}
	}
	s := NewServer("https://pi.example/", secret, store, converter, nil)
	kitchen, bedroom := &fakePlayer{waiting: time.Now()}, &fakePlayer{waiting: time.Now().Add(-time.Minute)}
	s.Add("kitchen", kitchen)
	s.Add("bedroom", bedroom)
	return s, kitchen, bedroom
}

func ask(t *testing.T, s *Server, namespace, name, payload string) answer {
	t.Helper()
	body := `{"header":{"namespace":"` + namespace + `","name":"` + name + `"},"payload":` + payload + `}`
	data, err := json.Marshal(s.handle([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	var got answer
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestMusic(t *testing.T) {
	s, kitchen, bedroom := newServer(t, "")
	find := func(id string) string {
		payload := `{"selectionCriteria":{"attributes":[{"type":"PLAYLIST","entityId":"` + id + `"},{"type":"MEDIA_TYPE","value":"PLAYLIST"}]}}`
		return ask(t, s, "Alexa.Media.Search", "GetPlayableContent", payload).Payload.Content.ID
	}
	for _, id := range []string{AnyPlaylist, ""} {
		if got := find(id); got != "maple.kitchen" {
			t.Errorf("%q found %q instead of the last used", id, got)
		}
	}
	if got := find("artist.someone-else"); got != "" {
		t.Errorf("someone else's music found %q", got)
	}
	for words, want := range map[string]string{"Maple Mix": "maple.kitchen", "Thriller": ""} {
		payload := `{"selectionCriteria":{"attributes":[{"type":"PLAYLIST","value":"` + words + `"},{"type":"MEDIA_TYPE","value":"PLAYLIST"}]}}`
		if got := ask(t, s, "Alexa.Media.Search", "GetPlayableContent", payload).Payload.Content.ID; got != want {
			t.Errorf("%q found %q", words, got)
		}
	}
	mine := func() string {
		payload := `{"selectionCriteria":{"attributes":[{"type":"LIBRARY","value":"MY_MUSIC"},{"type":"MEDIA_TYPE","value":"TRACK"}]}}`
		return ask(t, s, "Alexa.Media.Search", "GetPlayableContent", payload).Payload.Content.ID
	}
	s.Expect("gone")
	s.Expect("bedroom")
	s.Expect("kitchen")
	for _, want := range []string{"maple.bedroom", "maple.kitchen", "maple.kitchen"} {
		if got := mine(); got != want {
			t.Errorf("my music found %q, wanted %q", got, want)
		}
	}
	kitchen.empty = true
	if got := find(AnyPlaylist); got != "maple.bedroom" {
		t.Errorf("chose %q with an empty kitchen", got)
	}
	first := ask(t, s, "Alexa.Media.Playback", "Initiate", `{"contentId":"maple.bedroom"}`).Payload.PlaybackMethod.FirstItem
	if first.ID != "10" || first.DurationInMilliseconds != 1500 || first.Stream.OffsetInMilliseconds != 1500 ||
		!strings.HasPrefix(first.Stream.URI, "https://pi.example/audio/bedroom/10/"+songID+"/") {
		t.Errorf("first item is %+v", first)
	}
	if got := ask(t, s, "Alexa.Media.Playback", "Initiate", `{"contentId":"maple.kitchen"}`); got.Payload.Type != "CONTENT_NOT_FOUND" {
		t.Errorf("started an empty queue: %+v", got)
	}
	queue, media := "Alexa.Audio.PlayQueue", "Alexa.Media.PlayQueue"
	bare, wrapped := `{"id":"10","contentId":"maple.bedroom"}`, `{"value":{"id":"10","contentId":"maple.bedroom"}}`
	for _, step := range []struct{ namespace, name, payload, call, item string }{
		{queue, "GetNextItem", `{"currentItemReference":` + bare + `}`, "after 10", "11"},
		{queue, "GetPreviousItem", `{"currentItemReference":` + bare + `}`, "before 10", "9"},
		{queue, "JumpToItem", `{"currentItemReference":` + bare + `,"targetItemId":"15"}`, "jump 15", "15"},
		{media, "GetItem", `{"targetItemReference":` + wrapped + `}`, "item 10", "10"},
		{media, "SetShuffle", `{"enable":true,"currentItemReference":` + wrapped + `}`, "shuffle on", ""},
		{media, "SetLoop", `{"enable":true,"currentItemReference":` + wrapped + `}`, "loop all", ""},
		{media, "SetRepeat", `{"mode":{"status":"ONE"},"currentItemReference":` + wrapped + `}`, "loop one", ""},
	} {
		bedroom.calls = nil
		got := ask(t, s, step.namespace, step.name, step.payload)
		id := ""
		if got.Payload.Item != nil {
			id = got.Payload.Item.ID
		}
		if strings.Join(bedroom.calls, ",") != step.call || id != step.item || got.Header.Name == "ErrorResponse" {
			t.Errorf("%s: called %v, answered %+v", step.name, bedroom.calls, got)
		}
	}
	if got := ask(t, s, media, "GetView", `{"currentItemReference":`+wrapped+`}`); len(got.Payload.Items) != 2 {
		t.Errorf("view is %+v", got)
	}
	bedroom.empty = true
	if got := ask(t, s, queue, "GetNextItem", `{"currentItemReference":`+bare+`}`); !got.Payload.IsFinished || got.Payload.Item != nil {
		t.Errorf("the end is %+v", got)
	}
	for _, bad := range [][2]string{{"Alexa", "Dance"}, {queue, "GetNextItem"}} {
		if got := ask(t, s, bad[0], bad[1], `{}`); got.Header.Name != "ErrorResponse" {
			t.Errorf("%v gave %+v", bad, got)
		}
	}
}

func TestIcons(t *testing.T) {
	s, _, _ := newServer(t, "")
	for path, size := range map[string]int{"/icon.png": 512, "/icon-small.png": 108} {
		picture, err := png.DecodeConfig(get(t, s, path, "").Body)
		if err != nil || picture.Width != size || picture.Height != size {
			t.Errorf("%s is %+v, %v", path, picture, err)
		}
	}
}

func TestOnlyAlexaCanAsk(t *testing.T) {
	s, _, _ := newServer(t, "")
	real := newAmazon(t, certName, time.Hour)
	s.verifier = real.verifier()
	body := `{"header":{"namespace":"Alexa.Media.Search","name":"GetPlayableContent"},"payload":{}}`
	post := func(path string, header http.Header, body string) int {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header = header
		recorder := httptest.NewRecorder()
		s.Handler().ServeHTTP(recorder, request)
		return recorder.Code
	}
	path := "/music/" + s.secret.Path
	if code := post(path, real.header(body), body); code != 200 {
		t.Errorf("refused Alexa with %d", code)
	}
	if code := post(path, http.Header{}, body); code != 403 {
		t.Errorf("unsigned gave %d", code)
	}
	if code := post("/music/guess", real.header(body), body); code != 404 {
		t.Errorf("another path gave %d", code)
	}
	if code := post(path, http.Header{}, strings.Repeat("x", maxRequest+1)); code != 413 {
		t.Errorf("a huge request gave %d", code)
	}
}

func save(t *testing.T, s *Server, ffmpeg, ext string, duration float64, codec ...string) []byte {
	t.Helper()
	arguments := append([]string{"-v", "error", "-f", "lavfi", "-i", "sine=440:d=3"}, codec...)
	data, err := exec.Command(ffmpeg, append(arguments, "pipe:1")...).Output()
	if err != nil {
		t.Fatal(err)
	}
	slot, err := s.store.Reserve(int64(len(data)), songs.Unwanted)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = slot.Write(data)
	if err := slot.Save(maple.Track{ID: songID, Title: "Tone", Duration: duration}, ext); err != nil {
		t.Fatal(err)
	}
	return data
}

func get(t *testing.T, s *Server, address, bytesWanted string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, strings.TrimPrefix(address, "https://pi.example"), nil)
	if bytesWanted != "" {
		request.Header.Set("Range", "bytes="+bytesWanted)
	}
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, request)
	return recorder
}

func findFFmpeg(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg isn't installed")
	}
	return path
}

func TestAudio(t *testing.T) {
	ffmpeg := findFFmpeg(t)
	opus := []string{"-c:a", "libopus", "-f", "ogg"}
	for name, duration := range map[string]float64{"known length": 3, "unknown length": 0} {
		t.Run(name, func(t *testing.T) {
			s, kitchen, _ := newServer(t, ffmpeg)
			address, _ := s.audioAddress("kitchen", player.Item{Key: "10", Track: maple.Track{ID: songID}})
			go func() {
				time.Sleep(300 * time.Millisecond)
				save(t, s, ffmpeg, "opus", duration, opus...)
			}()
			whole := get(t, s, address, "")
			body := whole.Body.Bytes()
			if whole.Code != 200 || whole.Header().Get("Content-Type") != "audio/mpeg" || body[0] != 0xff || body[1]&0xe0 != 0xe0 {
				t.Fatalf("got %d, %d bytes starting %x", whole.Code, len(body), body[:min(4, len(body))])
			}
			if size := whole.Header().Get("Content-Length"); size == "" || len(body)%frameSize != 0 {
				t.Errorf("length is %q for %d bytes", size, len(body))
			}
			if part := get(t, s, address, "30000-30099"); part.Code != 206 || !bytes.Equal(part.Body.Bytes(), body[30000:30100]) {
				t.Errorf("a part gave %d and %d bytes", part.Code, part.Body.Len())
			}
			if strings.Join(kitchen.calls, ",") != "fetched 10,fetched 10" {
				t.Errorf("called %v", kitchen.calls)
			}
			check := exec.Command(ffmpeg, "-v", "error", "-i", "pipe:0", "-f", "s16le", "-ar", "8000", "-ac", "1", "pipe:1")
			check.Stdin = bytes.NewReader(body)
			sound, err := check.Output()
			if seconds := float64(len(sound)) / 16000; err != nil || seconds < 2.9 || seconds > 3.2 {
				t.Errorf("plays for %.2f seconds, %v", seconds, err)
			}
			for _, bad := range []string{strings.Replace(address, "/10/", "/11/", 1), strings.Replace(address, "kitchen", "bedroom", 1)} {
				if got := get(t, s, bad, ""); got.Code != 404 {
					t.Errorf("a changed address gave %d", got.Code)
				}
			}
		})
	}
}

func TestMP3IsSentAsItIs(t *testing.T) {
	ffmpeg := findFFmpeg(t)
	s, _, _ := newServer(t, ffmpeg)
	original := save(t, s, ffmpeg, "mp3", 3, "-c:a", "libmp3lame", "-f", "mp3")
	address, _ := s.audioAddress("kitchen", player.Item{Key: "10", Track: maple.Track{ID: songID}})
	if got := get(t, s, address, ""); !bytes.Equal(got.Body.Bytes(), original) {
		t.Errorf("changed an mp3: %d bytes from %d", got.Body.Len(), len(original))
	}
}

func TestBrokenSongs(t *testing.T) {
	ffmpeg := findFFmpeg(t)
	s, _, _ := newServer(t, ffmpeg)
	slot, _ := s.store.Reserve(4, songs.Unwanted)
	_, _ = slot.Write([]byte("nope"))
	if err := slot.Save(maple.Track{ID: songID, Duration: 3}, "opus"); err != nil {
		t.Fatal(err)
	}
	song, _ := s.store.Get(songID)
	for range 2 {
		if _, err := s.converter.Stream(t.Context(), song, s.store.Path(song)); err == nil || errors.Is(err, io.EOF) {
			t.Errorf("opened a broken song: %v", err)
		}
	}
}

func TestNoticesWhenAlexaNeverStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewServer("https://pi.example", Secret{Path: "x", Key: make([]byte, 32)}, nil, nil, nil)
		s.Add("kitchen", &fakePlayer{waiting: time.Now()})
		check := func(when string, want int) {
			t.Helper()
			if _, misses := s.Activity(); misses != want {
				t.Errorf("%s: %d misses, wanted %d", when, misses, want)
			}
		}
		search := func() { ask(t, s, "Alexa.Media.Search", "GetPlayableContent", `{}`) }
		search()
		check("just searched", 0)
		ask(t, s, "Alexa.Media.Playback", "Initiate", `{"contentId":"maple.kitchen"}`)
		time.Sleep(2 * time.Minute)
		check("it started", 0)
		search()
		time.Sleep(2 * time.Minute)
		check("it never started", 1)
		search()
		time.Sleep(2 * time.Minute)
		check("twice", 2)
		s.Renewed()
		check("refreshed", 0)
	})
}

func TestTheEndIsReadyBeforeTheSong(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song.mp3")
	if err := os.WriteFile(path, []byte("start"), 0o600); err != nil {
		t.Fatal(err)
	}
	job := &conversion{path: path, size: 100 * frameSize, known: true, written: 5, grew: make(chan struct{})}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	stream := &growing{ctx: ctx, job: job, file: file}
	defer stream.Close()
	if _, err := stream.Seek(-128, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	if end, err := io.ReadAll(stream); err != nil || !bytes.Equal(end, make([]byte, 128)) {
		t.Errorf("the end gave %d bytes, %v", len(end), err)
	}
	_, _ = stream.Seek(0, io.SeekStart)
	start := make([]byte, 5)
	if _, err := io.ReadFull(stream, start); err != nil || string(start) != "start" {
		t.Errorf("the start gave %q, %v", start, err)
	}
	if _, err := stream.Read(make([]byte, 10)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the middle didn't wait: %v", err)
	}
}
