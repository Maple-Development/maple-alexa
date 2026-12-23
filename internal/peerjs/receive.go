package peerjs

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/webrtc/v4"
)

const (
	heartbeat    = 5 * time.Second
	idleTimeout  = 20 * time.Second
	writeTimeout = 10 * time.Second
	maxSignal    = 256 << 10
)

var servers = []webrtc.ICEServer{
	{URLs: []string{"stun:stun.l.google.com:19302"}},
	{
		URLs:       []string{"turn:eu-0.turn.peerjs.com:3478", "turn:us-0.turn.peerjs.com:3478"},
		Username:   "peerjs",
		Credential: "peerjsp",
	},
}

type signal struct {
	Type    string          `json:"type"`
	Src     string          `json:"src,omitempty"`
	Dst     string          `json:"dst,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type offer struct {
	SDP           webrtc.SessionDescription `json:"sdp"`
	ConnectionID  string                    `json:"connectionId"`
	Serialization string                    `json:"serialization"`
}

type session struct {
	socket   *websocket.Conn
	sender   string
	receiver *receiver
	messages chan []byte
	fail     context.CancelCauseFunc

	mu           sync.Mutex
	connection   *webrtc.PeerConnection
	connectionID string
	channel      *webrtc.DataChannel
}

func Receive(ctx context.Context, api, transferID string, size int64, to io.Writer) (*Song, error) {
	address, err := url.Parse(strings.TrimRight(api, "/") + "/peerjs/peerjs")
	if err != nil {
		return nil, err
	}
	address.Scheme = strings.Replace(address.Scheme, "http", "ws", 1)
	address.RawQuery = url.Values{"key": {"peerjs"}, "id": {transferID}, "token": {rand.Text()}, "version": {"1.5.5"}}.Encode()

	ctx, fail := context.WithCancelCause(ctx)
	defer fail(nil)
	dialing, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	socket, _, err := websocket.Dial(dialing, address.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("couldn't reach the transfer server: %w", err)
	}
	defer socket.CloseNow()
	socket.SetReadLimit(maxSignal)

	s := &session{
		socket:   socket,
		sender:   transferID + "-sender",
		receiver: newReceiver(transferID, size, to),
		messages: make(chan []byte, 64),
		fail:     fail,
	}
	defer s.close()
	go s.listen(ctx)
	go s.beat(ctx)
	return s.receive(ctx)
}

func (s *session) receive(ctx context.Context) (*Song, error) {
	var parts assembler
	idle := time.NewTimer(idleTimeout)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-idle.C:
			return nil, errors.New("the other device stopped sending")
		case data := <-s.messages:
			idle.Reset(idleTimeout)
			message, closed, err := parts.add(data)
			if err != nil {
				return nil, err
			}
			if closed {
				return nil, errors.New("the other device closed the connection")
			}
			if message == nil {
				continue
			}
			ack, done, err := s.receiver.handle(message)
			if err != nil {
				return nil, err
			}
			if done {
				return s.receiver.song, nil
			}
			if ack != nil {
				if err := s.channel.Send(ack); err != nil {
					return nil, err
				}
			}
		}
	}
}

func (s *session) listen(ctx context.Context) {
	for {
		_, data, err := s.socket.Read(ctx)
		if err != nil {
			s.mu.Lock()
			waiting := s.channel == nil
			s.mu.Unlock()
			if waiting {
				s.fail(fmt.Errorf("lost the transfer server: %w", err))
			}
			return
		}
		var message signal
		if json.Unmarshal(data, &message) != nil {
			continue
		}
		switch message.Type {
		case "OFFER":
			err = s.answer(ctx, message)
		case "CANDIDATE":
			err = s.candidate(message)
		case "ID-TAKEN", "ERROR":
			err = fmt.Errorf("the transfer server refused: %s", message.Payload)
		}
		if err != nil {
			s.fail(err)
			return
		}
	}
}

func (s *session) answer(ctx context.Context, message signal) error {
	var given offer
	if err := json.Unmarshal(message.Payload, &given); err != nil {
		return err
	}
	if message.Src != s.sender || s.connection != nil {
		return nil
	}
	if given.Serialization != "binary" {
		return fmt.Errorf("unsupported serialization %q", given.Serialization)
	}
	connection, err := webrtc.NewPeerConnection(webrtc.Configuration{ICEServers: servers})
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.connection, s.connectionID = connection, given.ConnectionID
	s.mu.Unlock()

	connection.OnICECandidate(func(candidate *webrtc.ICECandidate) {
		if candidate != nil {
			_ = s.send(ctx, "CANDIDATE", map[string]any{"candidate": candidate.ToJSON()})
		}
	})
	connection.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			s.fail(errors.New("lost the connection to the other device"))
		}
	})
	connection.OnDataChannel(func(channel *webrtc.DataChannel) {
		s.mu.Lock()
		first := s.channel == nil
		if first {
			s.channel = channel
		}
		s.mu.Unlock()
		if !first {
			_ = channel.Close()
			return
		}
		channel.OnMessage(func(message webrtc.DataChannelMessage) {
			select {
			case s.messages <- message.Data:
			case <-ctx.Done():
			}
		})
	})
	if err := connection.SetRemoteDescription(given.SDP); err != nil {
		return err
	}
	answer, err := connection.CreateAnswer(nil)
	if err != nil {
		return err
	}
	if err := connection.SetLocalDescription(answer); err != nil {
		return err
	}
	return s.send(ctx, "ANSWER", map[string]any{"sdp": answer})
}

func (s *session) candidate(message signal) error {
	var payload struct {
		Candidate    webrtc.ICECandidateInit `json:"candidate"`
		ConnectionID string                  `json:"connectionId"`
	}
	if json.Unmarshal(message.Payload, &payload) != nil || message.Src != s.sender ||
		s.connection == nil || payload.ConnectionID != s.connectionID {
		return nil
	}
	_ = s.connection.AddICECandidate(payload.Candidate)
	return nil
}

func (s *session) send(ctx context.Context, kind string, payload map[string]any) error {
	payload["type"] = "data"
	payload["connectionId"] = s.connectionID
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.write(ctx, signal{Type: kind, Dst: s.sender, Payload: data})
}

func (s *session) write(ctx context.Context, message signal) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return s.socket.Write(ctx, websocket.MessageText, data)
}

func (s *session) beat(ctx context.Context) {
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.write(ctx, signal{Type: "HEARTBEAT"}) != nil {
				return
			}
		}
	}
}

func (s *session) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.connection != nil {
		_ = s.connection.Close()
	}
}
