package peerjs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
)

type Song struct {
	ID       string
	Title    string
	Artist   string
	Album    string
	Ext      string
	Duration float64
}

type receiver struct {
	transferID string
	size       int64
	to         io.Writer
	hash       hash.Hash
	song       *Song
	received   int64
	confirmed  int64
}

func newReceiver(transferID string, size int64, to io.Writer) *receiver {
	return &receiver{transferID: transferID, size: size, to: to, hash: sha256.New()}
}

func (r *receiver) handle(message map[string]any) (ack []byte, done bool, err error) {
	switch message["type"] {
	case "start":
		return r.start(message)
	case "chunk":
		return r.chunk(message)
	case "end":
		return nil, true, r.end(message)
	}
	return nil, false, fmt.Errorf("unexpected message %v", message["type"])
}

func (r *receiver) start(message map[string]any) ([]byte, bool, error) {
	if r.song != nil {
		return nil, false, errors.New("the song started twice")
	}
	if message["transferId"] != r.transferID || message["size"] != float64(r.size) ||
		message["chunkSize"] != float64(chunkSize) || message["sendWindow"] != float64(sendWindow) {
		return nil, false, errors.New("this isn't the song that was offered")
	}
	track, ok := message["track"].(map[string]any)
	if !ok {
		return nil, false, errors.New("the song has no details")
	}
	text := func(key string) string {
		value, _ := track[key].(string)
		return value
	}
	duration, _ := track["duration"].(float64)
	r.song = &Song{
		ID:       text("id"),
		Title:    text("title"),
		Artist:   text("artist"),
		Album:    text("album"),
		Ext:      strings.ToLower(text("ext")),
		Duration: duration,
	}
	return packAck(0), false, nil
}

func (r *receiver) chunk(message map[string]any) ([]byte, bool, error) {
	data, ok := message["bytes"].([]byte)
	if r.song == nil || !ok || message["offset"] != float64(r.received) {
		return nil, false, errors.New("the song arrived out of order")
	}
	if want := min(chunkSize, r.size-r.received); want == 0 || int64(len(data)) != want {
		return nil, false, errors.New("the song has the wrong size")
	}
	r.hash.Write(data)
	if _, err := r.to.Write(data); err != nil {
		return nil, false, err
	}
	r.received += int64(len(data))
	if r.received < r.size && r.received-r.confirmed < ackEvery {
		return nil, false, nil
	}
	r.confirmed = r.received
	return packAck(r.received), false, nil
}

func (r *receiver) end(message map[string]any) error {
	if r.song == nil || r.received != r.size {
		return errors.New("the song ended early")
	}
	if sum, _ := message["sha256"].(string); !strings.EqualFold(sum, hex.EncodeToString(r.hash.Sum(nil))) {
		return errors.New("the song arrived damaged")
	}
	return nil
}
