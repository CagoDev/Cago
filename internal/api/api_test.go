package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/api"
	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

func TestStatus(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		want := api.Status{State: vm.Running, PID: 4242}
		c := serve(t, &backend{status: want})

		got, err := c.Status(context.Background())
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if got != want {
			t.Errorf("Status = %+v, want %+v", got, want)
		}
	})
}

func TestStatusKeepsATranslatableError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		failure := fmt.Errorf("boot: %w", vm.ErrUnsupportedPath)
		c := serve(t, &backend{status: api.Status{State: vm.Stopping, Err: failure, PID: 4242}})

		got, err := c.Status(context.Background())
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if got.State != vm.Stopping || got.PID != 4242 || got.Err == nil {
			t.Fatalf("Status = %+v, want stopping, PID 4242 and an error", got)
		}
		checkTranslatable(t, got.Err, failure, "boot: unsupported host path")
	})
}

// checkTranslatable checks that err, received over the wire, renders as
// want in English and still holds the l10n messages of sent: it encodes
// like sent.
func checkTranslatable(t *testing.T, err, sent error, want string) {
	t.Helper()
	if got := l10n.New().Error(err); got != want {
		t.Errorf("Localizer.Error = %q, want %q", got, want)
	}
	if got, want := encodedIDs(l10n.Encode(err)), encodedIDs(l10n.Encode(sent)); got == "" || got != want {
		t.Errorf("received error has the messages %q, want %q", got, want)
	}
}

// encodedIDs lists the message IDs in the chain of e.
func encodedIDs(e *l10n.Encoded) string {
	var ids []string
	for ; e != nil; e = e.Cause {
		if e.ID != "" {
			ids = append(ids, e.ID)
		}
	}
	return strings.Join(ids, " ")
}

func TestStatusJSON(t *testing.T) {
	t.Parallel()
	h := api.NewHandler(&backend{status: api.Status{State: vm.Stopping, Err: errors.New("boot timed out"), PID: 4242}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	want := `{"state":"stopping","error":"boot timed out","failure":{"text":"boot timed out"},"pid":4242}` + "\n"
	if rec.Body.String() != want {
		t.Errorf("body = %s, want %s", rec.Body, want)
	}
}

func TestStatusWithAnEmptyError(t *testing.T) {
	t.Parallel()
	h := api.NewHandler(&backend{status: api.Status{State: vm.Stopping, Err: errors.New(""), PID: 4242}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if want := `{"state":"stopping","pid":4242}` + "\n"; rec.Body.String() != want {
		t.Errorf("body = %s, want %s", rec.Body, want)
	}
	var got api.Status
	if err := json.Unmarshal([]byte(`{"state":"stopping","failure":{},"pid":4242}`), &got); err != nil {
		t.Fatal(err)
	}
	if got.Err != nil {
		t.Errorf("Status with an empty failure: Err = %#v, want nil", got.Err)
	}
}

func TestStatusFromAnOlderAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// An agent of an earlier version sends the error only as text.
		c := serveHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":"stopping","error":"boot timed out","pid":4242}`))
		}))
		got, err := c.Status(context.Background())
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if got.State != vm.Stopping || got.PID != 4242 || got.Err == nil || l10n.New().Error(got.Err) != "boot timed out" {
			t.Errorf("Status = %+v, want stopping, PID 4242, error boot timed out", got)
		}
	})
}

func TestEnsureMountReturnsTheGuestDirectoryChosenByTheBackend(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var gotHostDir string
		c := serve(t, &backend{ensureMount: func(_ context.Context, hostDir string) (string, error) {
			gotHostDir = hostDir
			return "/mnt/e/Project/Cago_dev", nil
		}})

		guestDir, err := c.EnsureMount(context.Background(), `E:\Project\Cago_dev`)
		if err != nil {
			t.Fatalf("EnsureMount: %v", err)
		}
		if gotHostDir != `E:\Project\Cago_dev` {
			t.Errorf("backend got host dir %q, want %q", gotHostDir, `E:\Project\Cago_dev`)
		}
		if guestDir != "/mnt/e/Project/Cago_dev" {
			t.Errorf("EnsureMount = %q, want %q", guestDir, "/mnt/e/Project/Cago_dev")
		}
	})
}

// sentinels are the errors that must survive the trip over the wire.
var sentinels = []error{api.ErrNotRunning, vm.ErrUnsupportedPath}

// checkRemoteError checks that err matches want (and no other sentinel) and
// that it still carries the backend's message.
func checkRemoteError(t *testing.T, err, want error, msg string) {
	t.Helper()
	if err == nil {
		t.Fatal("got nil error")
	}
	for _, s := range sentinels {
		if got := errors.Is(err, s); got != (s == want) {
			t.Errorf("errors.Is(%v, %v) = %v, want %v", err, s, got, s == want)
		}
	}
	if !strings.Contains(err.Error(), msg) {
		t.Errorf("error %q does not contain the backend's message %q", err, msg)
	}
}

func TestStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stops := 0
		c := serve(t, &backend{stop: func(context.Context) error {
			stops++
			return nil
		}})

		if err := c.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if stops != 1 {
			t.Errorf("backend Stop called %d times, want 1", stops)
		}
	})
}

func TestStopNotRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		backendErr := fmt.Errorf("stop: %w", api.ErrNotRunning)
		c := serve(t, &backend{stop: func(context.Context) error { return backendErr }})

		err := c.Stop(context.Background())
		checkRemoteError(t, err, api.ErrNotRunning, backendErr.Error())
	})
}

func TestUnaryCallsHonourContextWhenTheAgentNeverAnswers(t *testing.T) {
	t.Parallel()
	calls := map[string]func(context.Context, *api.Client) error{
		"Status": func(ctx context.Context, c *api.Client) error {
			_, err := c.Status(ctx)
			return err
		},
		"EnsureMount": func(ctx context.Context, c *api.Client) error {
			_, err := c.EnsureMount(ctx, `C:\x`)
			return err
		},
		"Stop": func(ctx context.Context, c *api.Client) error { return c.Stop(ctx) },
		"Events": func(ctx context.Context, c *api.Client) error {
			_, err := c.Events(ctx)
			return err
		},
		"DialSSH": func(ctx context.Context, c *api.Client) error {
			conn, err := c.DialSSH(ctx)
			if conn != nil {
				conn.Close()
			}
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// The agent accepts the connection but never reads or answers.
				var held []net.Conn
				t.Cleanup(func() {
					for _, s := range held {
						s.Close()
					}
				})
				c := api.NewClient(func(context.Context) (net.Conn, error) {
					cl, s := bufferedPipe()
					held = append(held, s)
					return cl, nil
				})
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				start := time.Now()

				err := call(ctx, c)
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("error = %v, want context.DeadlineExceeded", err)
				}
				if d := time.Since(start); d != 10*time.Second {
					t.Errorf("returned after %v, want 10s", d)
				}
			})
		})
	}
}

func TestDialErrorIsReturned(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dialErr := errors.New("pipe not found")
		c := api.NewClient(func(context.Context) (net.Conn, error) { return nil, dialErr })

		if _, err := c.Status(context.Background()); !errors.Is(err, dialErr) {
			t.Errorf("Status error = %v, want %v", err, dialErr)
		}
	})
}

func TestHandlerRejectsMalformedMountRequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, body string
	}{
		{"truncated JSON", "{"},
		{"unknown field", `{"hostDir":"C:\\x","readOnly":true}`},
		{"trailing data", `{"hostDir":"C:\\x"} {}`},
		{"empty hostDir", `{"hostDir":""}`},
		{"missing hostDir", `{}`},
		{"over 64 KiB", `{"hostDir":"C:\\` + strings.Repeat("a", 64<<10) + `"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			called := false
			h := api.NewHandler(&backend{ensureMount: func(context.Context, string) (string, error) {
				called = true
				return "/mnt/c/x", nil
			}})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/mounts", strings.NewReader(tt.body)))

			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
			var body struct{ Code, Message string }
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("error body %q: %v", rec.Body, err)
			}
			if body.Code != "bad-request" || body.Message == "" {
				t.Errorf("error body = %+v, want code bad-request and a message", body)
			}
			if called {
				t.Error("backend was called for a malformed request")
			}
		})
	}
}

func TestHandlerAcceptsMountRequestOfJustUnder64KiB(t *testing.T) {
	t.Parallel()
	h := api.NewHandler(&backend{ensureMount: func(context.Context, string) (string, error) {
		return "/mnt/c/x", nil
	}})
	prefix, suffix := `{"hostDir":"C:\\`, `"}`
	body := prefix + strings.Repeat("a", 64<<10-len(prefix)-len(suffix)) + suffix
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/mounts", strings.NewReader(body)))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d; body %s", rec.Code, http.StatusOK, rec.Body)
	}
}

func TestEnsureMountErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		backendErr error
		want       error
	}{
		{"unsupported path", fmt.Errorf("mount \\\\server\\share: %w", vm.ErrUnsupportedPath), vm.ErrUnsupportedPath},
		{"not running", fmt.Errorf("mount: %w", api.ErrNotRunning), api.ErrNotRunning},
		{"other", errors.New("sshfs exited with status 1"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := serve(t, &backend{ensureMount: func(context.Context, string) (string, error) {
					return "", tt.backendErr
				}})

				_, err := c.EnsureMount(context.Background(), `\\server\share`)
				checkRemoteError(t, err, tt.want, tt.backendErr.Error())
			})
		})
	}
}

func TestRemoteErrorIsTranslatable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		backendErr := fmt.Errorf("mount: %w", vm.ErrUnsupportedPath)
		c := serve(t, &backend{ensureMount: func(context.Context, string) (string, error) { return "", backendErr }})

		_, err := c.EnsureMount(context.Background(), `\\server\share`)
		checkRemoteError(t, err, vm.ErrUnsupportedPath, backendErr.Error())
		// The client adds English prefixes in front of the agent's error,
		// which stays translatable.
		checkTranslatable(t, err, backendErr, "ensure mount: agent: mount: unsupported host path")
	})
}

func TestRemoteErrorFromAnOlderAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code string
		want error
	}{
		{"not-running", api.ErrNotRunning},
		{"unsupported-path", vm.ErrUnsupportedPath},
		{"internal", nil},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// An agent of an earlier version sends the message only as text.
				c := serveHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"code":"` + tc.code + `","message":"it broke"}`))
				}))
				err := c.Stop(context.Background())
				checkRemoteError(t, err, tc.want, "it broke")
				if got, want := l10n.New().Error(err), "stop: agent: it broke"; got != want {
					t.Errorf("Localizer.Error = %q, want %q", got, want)
				}
			})
		})
	}
}

func TestErrorBodyJSON(t *testing.T) {
	t.Parallel()
	h := api.NewHandler(&backend{stop: func(context.Context) error { return errors.New("it broke") }})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/stop", nil))
	want := `{"code":"internal","message":"it broke","failure":{"text":"it broke"}}` + "\n"
	if rec.Code != http.StatusInternalServerError || rec.Body.String() != want {
		t.Errorf("response = %d %s, want 500 %s", rec.Code, rec.Body, want)
	}
}
