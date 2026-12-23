package peerjs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

type samples struct {
	Values              []struct{ JSON, Hex string }
	Bytes, Small, Close string
	Parts               []string
}

func load(t *testing.T) samples {
	t.Helper()
	data, err := os.ReadFile("testdata/peerjs.json")
	if err != nil {
		t.Fatal(err)
	}
	var loaded samples
	if err := json.Unmarshal(data, &loaded); err != nil {
		t.Fatal(err)
	}
	return loaded
}

func decode(t *testing.T, text string) []byte {
	t.Helper()
	data, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestUnpackMatchesPeerJS(t *testing.T) {
	for _, sample := range load(t).Values {
		got, err := unpack(decode(t, sample.Hex))
		if err != nil {
			t.Errorf("%s: %v", sample.JSON, err)
			continue
		}
		if list, ok := got.([]any); ok && len(list) == 0 {
			got = []any{}
		}
		var want any
		_ = json.Unmarshal([]byte(sample.JSON), &want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%.40s: got %v", sample.JSON, got)
		}
	}
}

func TestUnpackRefusesBrokenMessages(t *testing.T) {
	whole := decode(t, load(t).Bytes)
	for size := range whole {
		if _, err := unpack(whole[:size]); err == nil {
			t.Fatalf("accepted a message cut off at %d", size)
		}
	}
	for _, broken := range []string{"dfffffffff", "ddffffffff", "dbffffffff", "d4", "c7", string(bytes.Repeat([]byte("91"), 1000))} {
		if _, err := unpack(decode(t, broken)); err == nil {
			t.Errorf("accepted %.20s", broken)
		}
	}
}

func FuzzAssemble(f *testing.F) {
	f.Add([]byte{0x81, 0xb1, 'a', 0x05})
	f.Fuzz(func(_ *testing.T, data []byte) {
		var parts assembler
		_, _, _ = parts.add(data)
	})
}

func TestAssembleJoinsParts(t *testing.T) {
	sample := load(t)
	for _, order := range [][]int{{0, 1}, {1, 0}} {
		var parts assembler
		first, _, err := parts.add(decode(t, sample.Parts[order[0]]))
		if err != nil || first != nil {
			t.Fatalf("first part gave %v, %v", first, err)
		}
		message, _, err := parts.add(decode(t, sample.Parts[order[1]]))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := message["bytes"].([]byte)
		if len(data) != chunkSize || data[300] != byte(300%251) || len(parts.waiting) != 0 {
			t.Fatalf("joined %d bytes, %d waiting", len(data), len(parts.waiting))
		}
	}
	var parts assembler
	if _, closed, err := parts.add(decode(t, sample.Close)); !closed || err != nil {
		t.Errorf("close gave %v, %v", closed, err)
	}
}

func song(size int64) map[string]any {
	return map[string]any{
		"type": "start", "transferId": "t", "size": float64(size),
		"chunkSize": float64(chunkSize), "sendWindow": float64(sendWindow),
		"track": map[string]any{"id": "one", "title": "Night Drive", "ext": "MP3", "duration": 3.5},
	}
}

func TestReceiveSong(t *testing.T) {
	data := bytes.Repeat([]byte("maple"), 30_000)
	sum := sha256.Sum256(data)
	var saved bytes.Buffer
	r := newReceiver("t", int64(len(data)), &saved)
	ack, _, err := r.handle(song(int64(len(data))))
	if err != nil || !bytes.Equal(ack, packAck(0)) {
		t.Fatalf("start gave %x, %v", ack, err)
	}
	acked, since := 0, 0
	for at := 0; at < len(data); at += chunkSize {
		part := data[at:min(at+chunkSize, len(data))]
		ack, _, err := r.handle(map[string]any{"type": "chunk", "offset": float64(at), "bytes": part})
		if err != nil {
			t.Fatal(err)
		}
		if since += len(part); since > sendWindow {
			t.Fatal("went past the send window without an ack")
		}
		if ack != nil {
			acked, since = at+len(part), 0
		}
	}
	if acked != len(data) {
		t.Errorf("last ack was for %d of %d", acked, len(data))
	}
	_, done, err := r.handle(map[string]any{"type": "end", "sha256": hex.EncodeToString(sum[:])})
	if err != nil || !done || !bytes.Equal(saved.Bytes(), data) || r.song.Title != "Night Drive" || r.song.Ext != "mp3" {
		t.Errorf("end gave %v, %v, %+v", done, err, r.song)
	}
}

func TestReceiveRefusesTheWrongSong(t *testing.T) {
	start := func(key string, value any) map[string]any {
		message := song(4)
		message[key] = value
		return message
	}
	chunk := func(offset float64, data string) map[string]any {
		return map[string]any{"type": "chunk", "offset": offset, "bytes": []byte(data)}
	}
	for name, messages := range map[string][]map[string]any{
		"another transfer": {start("transferId", "x")},
		"another size":     {start("size", 5.0)},
		"no details":       {start("track", nil)},
		"started twice":    {song(4), song(4)},
		"no start":         {chunk(0, "abcd")},
		"wrong offset":     {song(4), chunk(1, "abcd")},
		"too short":        {song(4), chunk(0, "abc")},
		"too long":         {song(4), chunk(0, "abcde")},
		"extra chunk":      {song(4), chunk(0, "abcd"), chunk(4, "")},
		"ended early":      {song(4), {"type": "end", "sha256": ""}},
		"damaged":          {song(4), chunk(0, "abcd"), {"type": "end", "sha256": "00"}},
		"unknown":          {{"type": "hello"}},
	} {
		r := newReceiver("t", 4, &bytes.Buffer{})
		var err error
		for _, message := range messages {
			_, _, err = r.handle(message)
		}
		if err == nil {
			t.Errorf("accepted: %s", name)
		}
	}
}
