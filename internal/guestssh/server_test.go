package guestssh_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"net"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// exit describes how the test server ends a session.
type exit struct {
	status int
	signal string
	// missing ends the session without exit-status or exit-signal.
	missing bool
	// dropConn closes the whole connection instead of ending the session.
	dropConn bool
}

// handler is the program the test server runs for an exec or shell request.
// It receives the session channel and returns how the session ends.
type handler func(ch ssh.Channel) exit

// size is a terminal size in columns and rows.
type size struct{ cols, rows int }

// recorded is what the test server observed on one session.
type recorded struct {
	term          string
	ptySize       size
	windowChanges []size
	command       string
	shell         bool
}

// eventLog is an ordered log shared by the test server and fake terminals.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

// testServer is an in-process SSH server standing in for the VM's sshd.
type testServer struct {
	signer     ssh.Signer
	authorized []byte // client public key, wire format
	handler    handler
	log        *eventLog
	// extraHostKeys are offered in addition to signer.
	extraHostKeys []ssh.Signer
	// done is closed when serve has returned.
	done chan struct{}

	mu       sync.Mutex
	refused  map[string]bool
	user     string
	sessions []*recorded
	conn     net.Conn
}

// freeze makes the server stop reading from its connection, as a hung VM
// would, until the connection is closed.
func (s *testServer) freeze() {
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	conn.(*pipeConn).freezeReads()
}

// refuse makes the server reject session requests of the given type, such
// as "pty-req" or "shell".
func (s *testServer) refuse(reqType string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused == nil {
		s.refused = make(map[string]bool)
	}
	s.refused[reqType] = true
}

func newTestServer(t *testing.T, authorizedKey []byte, h handler) *testServer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(authorizedKey)
	if err != nil {
		t.Fatalf("parse authorized key: %v", err)
	}
	return &testServer{signer: signer, authorized: pub.Marshal(), handler: h, log: &eventLog{}, done: make(chan struct{})}
}

// addECDSAHostKey makes the server also offer an ECDSA host key, which
// x/crypto clients prefer to ed25519 by default, and returns it in
// authorized_keys format. It must be called before the server is connected.
func (s *testServer) addECDSAHostKey(t *testing.T) []byte {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	s.extraHostKeys = append(s.extraHostKeys, signer)
	return ssh.MarshalAuthorizedKey(signer.PublicKey())
}

// hostKey returns the server's host key in authorized_keys format.
func (s *testServer) hostKey() []byte {
	return ssh.MarshalAuthorizedKey(s.signer.PublicKey())
}

func (s *testServer) session(i int) recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.sessions) {
		return recorded{}
	}
	r := *s.sessions[i]
	r.windowChanges = append([]size(nil), r.windowChanges...)
	return r
}

func (s *testServer) loggedUser() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.user
}

// serve runs the server side of one connection until it ends.
func (s *testServer) serve(conn net.Conn) {
	defer close(s.done)
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(md ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			s.mu.Lock()
			s.user = md.User()
			s.mu.Unlock()
			if string(key.Marshal()) != string(s.authorized) {
				return nil, errUnauthorized
			}
			return &ssh.Permissions{}, nil
		},
	}
	cfg.AddHostKey(s.signer)
	for _, k := range s.extraHostKeys {
		cfg.AddHostKey(k)
	}
	sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		conn.Close()
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	var wg sync.WaitGroup
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "unknown channel type")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.serveSession(sc, ch, chReqs)
		}()
	}
	wg.Wait()
}

type serverError string

func (e serverError) Error() string { return string(e) }

const errUnauthorized = serverError("unauthorized key")

func (s *testServer) serveSession(sc *ssh.ServerConn, ch ssh.Channel, reqs <-chan *ssh.Request) {
	rec := &recorded{}
	s.mu.Lock()
	s.sessions = append(s.sessions, rec)
	s.mu.Unlock()

	done := make(chan struct{})
	started := false
	for req := range reqs {
		s.mu.Lock()
		refused := s.refused[req.Type]
		s.mu.Unlock()
		if refused {
			req.Reply(false, nil)
			continue
		}
		switch req.Type {
		case "pty-req":
			var p struct {
				Term             string
				Cols, Rows, W, H uint32
				Modes            string
			}
			if err := ssh.Unmarshal(req.Payload, &p); err != nil {
				req.Reply(false, nil)
				continue
			}
			s.mu.Lock()
			rec.term, rec.ptySize = p.Term, size{int(p.Cols), int(p.Rows)}
			s.mu.Unlock()
			s.log.add("pty-req")
			req.Reply(true, nil)
		case "signal":
			var p struct{ Name string }
			if err := ssh.Unmarshal(req.Payload, &p); err == nil {
				s.log.add("signal:" + p.Name)
			}
		case "window-change":
			var p struct{ Cols, Rows, W, H uint32 }
			if err := ssh.Unmarshal(req.Payload, &p); err == nil {
				s.mu.Lock()
				rec.windowChanges = append(rec.windowChanges, size{int(p.Cols), int(p.Rows)})
				s.mu.Unlock()
			}
			if req.WantReply {
				req.Reply(true, nil)
			}
		case "exec", "shell":
			if started {
				req.Reply(false, nil)
				continue
			}
			s.mu.Lock()
			if req.Type == "exec" {
				var p struct{ Command string }
				if err := ssh.Unmarshal(req.Payload, &p); err != nil {
					s.mu.Unlock()
					req.Reply(false, nil)
					continue
				}
				rec.command = p.Command
			} else {
				rec.shell = true
			}
			s.mu.Unlock()
			s.log.add(req.Type)
			started = true
			req.Reply(true, nil)
			go func() {
				defer close(done)
				e := s.handler(ch)
				switch {
				case e.dropConn:
					sc.Close()
					return
				case e.missing:
				case e.signal != "":
					ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
						Signal     string
						CoreDumped bool
						Error      string
						Lang       string
					}{Signal: e.signal}))
				default:
					var b [4]byte
					binary.BigEndian.PutUint32(b[:], uint32(e.status))
					ch.SendRequest("exit-status", false, b[:])
				}
				ch.Close()
			}()
		default:
			if req.WantReply {
				req.Reply(false, nil)
			}
		}
	}
	if started {
		<-done
	}
	ch.Close()
}
