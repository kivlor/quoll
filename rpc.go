package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// The warm-model protocol: framed JSON over the daemon's Unix domain socket —
// no HTTP, no dependencies (PLAN §Protocol). One frame per message, each
// prefixed with a 4-byte big-endian length:
//
//	hello    (server → client, on connect): {version, digest, engine}
//	generate (client → server): {id, msgs, thinking, maxTokens, seed, tools}
//	cancel   (client → server): abort the in-flight generation for that id
//	result   (server → client): {id, reasoning, text} or {id, error}

const (
	frameHello    = "hello"
	frameGenerate = "generate"
	frameCancel   = "cancel"
	frameResult   = "result"

	maxFrameBytes = 64 << 20 // a full transcript with tool results stays well under this

	helloTimeout = 5 * time.Second // handshake read deadline
	dialTimeout  = 2 * time.Second
	cancelDrain  = 2 * time.Second // wait for the daemon's ack after a cancel
)

// rpcFrame is the single envelope for every protocol message; fields the kind
// does not use stay zero and are omitted on the wire. Thinking is always
// sent (false is meaningful), so it has no omitempty.
type rpcFrame struct {
	Kind      string    `json:"kind"`
	Version   string    `json:"version,omitempty"` // hello
	Digest    string    `json:"digest,omitempty"`  // hello
	Engine    string    `json:"engine,omitempty"`  // hello
	ID        uint64    `json:"id,omitempty"`
	Msgs      []message `json:"msgs,omitempty"`      // generate
	Thinking  bool      `json:"thinking"`            // generate
	MaxTokens int       `json:"maxTokens,omitempty"` // generate
	Seed      uint32    `json:"seed,omitempty"`      // generate
	Tools     []toolDef `json:"tools,omitempty"`     // generate
	Reasoning string    `json:"reasoning,omitempty"` // result
	Text      string    `json:"text,omitempty"`      // result
	Error     string    `json:"error,omitempty"`     // result
}

func writeFrame(w io.Writer, f rpcFrame) error {
	buf, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if len(buf) > maxFrameBytes {
		return fmt.Errorf("frame too large: %d bytes", len(buf))
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(buf)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(buf)
	return err
}

func readFrame(r io.Reader) (rpcFrame, error) {
	var f rpcFrame
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return f, err
	}
	if n := binary.BigEndian.Uint32(hdr[:]); n > maxFrameBytes {
		return f, fmt.Errorf("frame too large: %d bytes", n)
	}
	buf := make([]byte, binary.BigEndian.Uint32(hdr[:]))
	if _, err := io.ReadFull(r, buf); err != nil {
		return f, err
	}
	return f, json.Unmarshal(buf, &f)
}

// helloMismatchError reports a daemon that answers the handshake with a
// different version or socket digest: the client kills it (it unlinks its
// socket on the way out) and respawns.
type helloMismatchError struct {
	hello       rpcFrame
	wantVersion string
	wantDigest  string
}

func (e *helloMismatchError) Error() string {
	if e.hello.Version != e.wantVersion {
		return fmt.Sprintf("daemon version %s does not match client %s", e.hello.Version, e.wantVersion)
	}
	return fmt.Sprintf("daemon digest %s does not match client %s", e.hello.Digest, e.wantDigest)
}

func isHelloMismatch(err error) bool {
	var mm *helloMismatchError
	return errors.As(err, &mm)
}

// remoteEngine is the client half of the daemon: it satisfies generator by
// shipping each turn over the socket. Request config (thinking, budget,
// seed, tools) is bound at construction — it is constant for one CLI run —
// while the seed's per-turn increment stays engine-side, inside the daemon.
type remoteEngine struct {
	conn net.Conn
	rc   requestConfig
	next uint64
	dead bool // poisoned after a cancel or protocol error: no further calls
}

// dialRemote connects to a daemon socket and checks the handshake. The
// returned hello lets the caller print the engine: line cheaply.
func dialRemote(sock string, lc loadConfig) (*remoteEngine, rpcFrame, error) {
	conn, err := net.DialTimeout("unix", sock, dialTimeout)
	if err != nil {
		return nil, rpcFrame{}, err
	}
	_ = conn.SetDeadline(time.Now().Add(helloTimeout))
	hello, err := readFrame(conn)
	_ = conn.SetDeadline(time.Time{})
	if err != nil {
		_ = conn.Close()
		return nil, rpcFrame{}, fmt.Errorf("daemon handshake: %w", err)
	}
	if hello.Kind != frameHello {
		_ = conn.Close()
		return nil, rpcFrame{}, fmt.Errorf("daemon sent %q, want hello", hello.Kind)
	}
	digest := daemonDigest(lc)
	if hello.Version != version || hello.Digest != digest {
		_ = conn.Close()
		return nil, rpcFrame{}, &helloMismatchError{hello: hello, wantVersion: version, wantDigest: digest}
	}
	return &remoteEngine{conn: conn}, hello, nil
}

func (r *remoteEngine) Generate(ctx context.Context, msgs []message) (reasoning, text string, err error) {
	if r.dead {
		return "", "", fmt.Errorf("daemon connection lost")
	}
	id := r.next
	r.next++
	req := rpcFrame{
		Kind: frameGenerate, ID: id, Msgs: msgs,
		Thinking: r.rc.Thinking, MaxTokens: r.rc.MaxTokens, Seed: r.rc.Seed, Tools: r.rc.Tools,
	}
	if err := writeFrame(r.conn, req); err != nil {
		r.dead = true
		return "", "", fmt.Errorf("send generate: %w", err)
	}
	type reply struct {
		f   rpcFrame
		err error
	}
	ch := make(chan reply, 1)
	go func() {
		f, err := readFrame(r.conn)
		ch <- reply{f, err}
	}()
	select {
	case <-ctx.Done():
		// Ctrl-C: tell the daemon to drop the in-flight request, then drain
		// briefly so its ack is not misread as a later reply. The CLI is
		// exiting, so a lost connection here only costs a respawn later.
		_ = writeFrame(r.conn, rpcFrame{Kind: frameCancel, ID: id})
		select {
		case <-ch:
		case <-time.After(cancelDrain):
			r.dead = true
		}
		return "", "", ctx.Err()
	case rep := <-ch:
		if rep.err != nil {
			r.dead = true
			return "", "", fmt.Errorf("daemon connection lost: %w", rep.err)
		}
		if rep.f.Kind != frameResult || rep.f.ID != id {
			r.dead = true
			return "", "", fmt.Errorf("daemon protocol error: %s frame for request %d", rep.f.Kind, rep.f.ID)
		}
		if rep.f.Error != "" {
			return "", "", fmt.Errorf("daemon: %s", rep.f.Error)
		}
		return rep.f.Reasoning, rep.f.Text, nil
	}
}

func (r *remoteEngine) Close() { _ = r.conn.Close() }
