package socketio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	maxMessage   = 4 << 20
	writeTimeout = 10 * time.Second
	minBackoff   = time.Second
	maxBackoff   = 30 * time.Second
)

var ErrDisconnected = errors.New("not connected to Maple")

type Reply func(value any)

type Handler func(args []json.RawMessage, reply Reply)

type TokenSource interface {
	Token(ctx context.Context, renew bool) (string, error)
}

type Client struct {
	url       string
	tokens    TokenSource
	handlers  map[string]Handler
	onConnect func(ctx context.Context)

	mu     sync.Mutex
	conn   *websocket.Conn
	nextID int
	acks   map[int]chan []json.RawMessage
}

type event struct {
	name  string
	args  []json.RawMessage
	reply Reply
}

func New(server string, tokens TokenSource) (*Client, error) {
	address, err := url.Parse(server)
	if err != nil {
		return nil, err
	}
	address.Scheme = strings.Replace(address.Scheme, "http", "ws", 1)
	address.Path = strings.TrimRight(address.Path, "/") + "/socket.io/"
	address.RawQuery = "EIO=4&transport=websocket"
	return &Client{url: address.String(), tokens: tokens, handlers: map[string]Handler{}}, nil
}

func (c *Client) On(name string, handler Handler) {
	c.handlers[name] = handler
}

func (c *Client) OnConnect(handler func(ctx context.Context)) {
	c.onConnect = handler
}

func (c *Client) Token(ctx context.Context, renew bool) (string, error) {
	if c == nil || c.tokens == nil {
		return "", ErrDisconnected
	}
	return c.tokens.Token(ctx, renew)
}

func (c *Client) Run(ctx context.Context) error {
	backoff := minBackoff
	renew := false
	for {
		connected, err := c.session(ctx, renew)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		renew = err != nil && strings.Contains(err.Error(), "Invalid session")
		if connected {
			backoff = minBackoff
		}
		slog.Warn("disconnected from Maple", "error", err, "retry", backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (c *Client) session(ctx context.Context, renew bool) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	token, err := c.tokens.Token(ctx, renew)
	if err != nil {
		return false, err
	}
	conn, response, err := websocket.Dial(ctx, c.url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		if response != nil {
			return false, fmt.Errorf("Maple answered %s", response.Status)
		}
		return false, err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxMessage)

	events := make(chan event, 64)
	var worker sync.WaitGroup
	worker.Go(func() {
		for next := range events {
			c.handlers[next.name](next.args, next.reply)
		}
	})
	defer worker.Wait()
	defer close(events)
	defer c.drop(conn)

	timeout := 45 * time.Second
	connected := false
	for {
		message, err := read(ctx, conn, timeout)
		if err != nil {
			return connected, err
		}
		if len(message) == 0 {
			continue
		}
		switch message[0] {
		case '0':
			var opened struct{ PingInterval, PingTimeout int }
			if err := json.Unmarshal(message[1:], &opened); err != nil {
				return connected, err
			}
			timeout = time.Duration(opened.PingInterval+opened.PingTimeout) * time.Millisecond
			if err := write(ctx, conn, []byte("40")); err != nil {
				return connected, err
			}
		case '1':
			return connected, errors.New("Maple closed the connection")
		case '2':
			if err := write(ctx, conn, append([]byte{'3'}, message[1:]...)); err != nil {
				return connected, err
			}
		case '4':
			if len(message) < 2 {
				continue
			}
			switch body := message[2:]; message[1] {
			case '0':
				connected = true
				c.adopt(conn)
				if c.onConnect != nil {
					worker.Go(func() { c.onConnect(ctx) })
				}
			case '1':
				return connected, errors.New("Maple disconnected this device")
			case '2':
				if next, ok := c.parseEvent(ctx, conn, body); ok {
					select {
					case events <- next:
					case <-ctx.Done():
						return connected, ctx.Err()
					}
				}
			case '3':
				c.resolve(body)
			case '4':
				var refused struct{ Message string }
				_ = json.Unmarshal(body, &refused)
				return connected, errors.New(refused.Message)
			}
		}
	}
}

func (c *Client) parseEvent(ctx context.Context, conn *websocket.Conn, body []byte) (event, bool) {
	id, body := splitID(body)
	var args []json.RawMessage
	var name string
	if json.Unmarshal(body, &args) != nil || len(args) == 0 || json.Unmarshal(args[0], &name) != nil {
		return event{}, false
	}
	if c.handlers[name] == nil {
		return event{}, false
	}
	reply := func(value any) {
		if id < 0 {
			return
		}
		data, err := json.Marshal([]any{value})
		if err == nil {
			err = write(ctx, conn, append([]byte("43"+strconv.Itoa(id)), data...))
		}
		if err != nil {
			slog.Warn("couldn't answer Maple", "event", name, "error", err)
		}
	}
	return event{name: name, args: args[1:], reply: reply}, true
}

func (c *Client) adopt(conn *websocket.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.conn = conn
	c.acks = map[int]chan []json.RawMessage{}
}

func (c *Client) drop(conn *websocket.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != conn {
		return
	}
	for _, ack := range c.acks {
		close(ack)
	}
	c.conn, c.acks = nil, nil
}

func (c *Client) resolve(body []byte) {
	id, body := splitID(body)
	var args []json.RawMessage
	if json.Unmarshal(body, &args) != nil {
		return
	}
	c.mu.Lock()
	ack := c.acks[id]
	delete(c.acks, id)
	c.mu.Unlock()
	if ack != nil {
		ack <- args
	}
}

func (c *Client) Emit(ctx context.Context, name string, value any) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return ErrDisconnected
	}
	data, err := json.Marshal([]any{name, value})
	if err != nil {
		return err
	}
	return write(ctx, conn, append([]byte("42"), data...))
}

func (c *Client) Ask(ctx context.Context, name string, value, answer any) error {
	data, err := json.Marshal([]any{name, value})
	if err != nil {
		return err
	}
	c.mu.Lock()
	conn := c.conn
	if conn == nil {
		c.mu.Unlock()
		return ErrDisconnected
	}
	id := c.nextID
	c.nextID++
	ack := make(chan []json.RawMessage, 1)
	c.acks[id] = ack
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.acks, id)
		c.mu.Unlock()
	}()

	if err := write(ctx, conn, append([]byte("42"+strconv.Itoa(id)), data...)); err != nil {
		return err
	}
	select {
	case args, ok := <-ack:
		if !ok {
			return ErrDisconnected
		}
		if len(args) == 0 {
			return errors.New("Maple sent an empty answer")
		}
		return json.Unmarshal(args[0], answer)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func splitID(body []byte) (int, []byte) {
	end := bytes.IndexFunc(body, func(r rune) bool { return r < '0' || r > '9' })
	if end <= 0 {
		return -1, body
	}
	id, err := strconv.Atoi(string(body[:end]))
	if err != nil {
		return -1, body
	}
	return id, body[end:]
}

func read(ctx context.Context, conn *websocket.Conn, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, message, err := conn.Read(ctx)
	return message, err
}

func write(ctx context.Context, conn *websocket.Conn, message []byte) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, message)
}
