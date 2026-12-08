package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/CagoDev/cago/internal/l10n"
	"github.com/CagoDev/cago/internal/vm"
)

// collect reads events until the channel is closed.
func collect(ch <-chan vm.Event) []vm.Event {
	var got []vm.Event
	for ev := range ch {
		got = append(got, ev)
	}
	return got
}

// sampleEvents holds a value of every vm event type, with every field set.
var sampleEvents = []vm.Event{
	vm.StateChanged{From: vm.Starting, To: vm.Stopping, Err: fmt.Errorf("boot: %w", vm.ErrUnsupportedPath)},
	vm.Progress{Stage: vm.StageProvisioning},
}

// vmEventTypes returns the names of the types in package vm that have an
// EventType method, by parsing its source, so that a new vm event type cannot
// be added without being covered by sampleEvents.
func vmEventTypes(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "vm", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var names []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != "EventType" {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			names = append(names, recv.(*ast.Ident).Name)
		}
	}
	slices.Sort(names)
	return names
}

func TestSampleEventsCoverEveryVMEventType(t *testing.T) {
	t.Parallel()
	var covered []string
	for _, ev := range sampleEvents {
		covered = append(covered, reflect.TypeOf(ev).Name())
	}
	slices.Sort(covered)
	if want := vmEventTypes(t); !slices.Equal(covered, want) {
		t.Errorf("sampleEvents covers %v, but package vm has event types %v", covered, want)
	}
}

func TestEveryVMEventTypeRoundTrips(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := serve(t, &backend{watch: func(context.Context) (vm.State, <-chan vm.Event) {
			ch := make(chan vm.Event, len(sampleEvents))
			for _, ev := range sampleEvents {
				ch <- ev
			}
			close(ch)
			return vm.Running, ch
		}})

		sub, err := c.Events(context.Background())
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		// An error arrives as a restored error, not the value sent: the
		// events are compared by their JSON form, which holds the encoded
		// error with its messages.
		got := collect(sub.Events())
		if g, w := jsonOf(t, got), jsonOf(t, sampleEvents); g != w {
			t.Errorf("events = %s, want %s", g, w)
		}
		for i, ev := range got {
			if sc, ok := ev.(vm.StateChanged); ok {
				checkTranslatable(t, sc.Err, sampleEvents[i].(vm.StateChanged).Err, "boot: unsupported host path")
			}
		}
		if err := sub.Err(); err != nil {
			t.Errorf("Err = %v", err)
		}
	})
}

// jsonOf returns the JSON form of v.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStateChangedFromAnOlderAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// An agent of an earlier version sends the error only as text.
		c := serveHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"type":"state","data":"starting"}` + "\n" +
				`{"type":"state-changed","data":{"from":"starting","to":"stopping","error":"boot timed out"}}` + "\n"))
		}))
		sub, err := c.Events(context.Background())
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		got := collect(sub.Events())
		if len(got) != 1 {
			t.Fatalf("events = %#v, want one", got)
		}
		sc, ok := got[0].(vm.StateChanged)
		if !ok || sc.From != vm.Starting || sc.To != vm.Stopping || sc.Err == nil || l10n.New().Error(sc.Err) != "boot timed out" {
			t.Errorf("event = %#v, want starting -> stopping with boot timed out", got[0])
		}
	})
}

// unknownEvent is an event type that package api does not know.
type unknownEvent struct{}

func (unknownEvent) EventType() string { return "from-the-future" }

func TestUnknownEventTypeEndsTheStreamWithAnError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := serve(t, &backend{watch: func(context.Context) (vm.State, <-chan vm.Event) {
			ch := make(chan vm.Event, 2)
			ch <- unknownEvent{}
			ch <- vm.Progress{Stage: vm.StageStartingVM}
			close(ch)
			return vm.Starting, ch
		}})

		sub, err := c.Events(context.Background())
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if got := collect(sub.Events()); len(got) != 0 {
			t.Errorf("events = %#v, want none", got)
		}
		if err := sub.Err(); err == nil || !strings.Contains(err.Error(), "from-the-future") {
			t.Errorf("Err = %v, want an error naming the unknown type", err)
		}
	})
}

func TestCancellingEventsEndsTheSubscriptionOnBothSides(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		send := make(chan vm.Event)
		agentDone := make(chan struct{})
		c := serve(t, &backend{watch: func(ctx context.Context) (vm.State, <-chan vm.Event) {
			ch := make(chan vm.Event)
			go func() {
				defer close(agentDone)
				defer close(ch)
				for {
					select {
					case ev := <-send:
						select {
						case ch <- ev:
						case <-ctx.Done():
							return
						}
					case <-ctx.Done():
						return
					}
				}
			}()
			return vm.Running, ch
		}})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		sub, err := c.Events(ctx)
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		send <- vm.Progress{Stage: vm.StageProvisioning}
		if ev := <-sub.Events(); ev != (vm.Progress{Stage: vm.StageProvisioning}) {
			t.Errorf("event = %#v", ev)
		}
		synctest.Wait()
		if err := sub.Err(); err != nil {
			t.Errorf("Err while open = %v, want nil", err)
		}

		cancel()
		if got := collect(sub.Events()); len(got) != 0 {
			t.Errorf("events after cancel = %#v, want none", got)
		}
		if err := sub.Err(); !errors.Is(err, context.Canceled) {
			t.Errorf("Err = %v, want context.Canceled", err)
		}
		<-agentDone // the agent side saw the client go away
	})
}

// TestErrIsSetOnceEventsIsClosed runs outside a synctest bubble, with real
// scheduling, so that a consumer woken by the close of Events can race with
// the subscription recording its final error.
func TestErrIsSetOnceEventsIsClosed(t *testing.T) {
	t.Parallel()
	c := serve(t, &backend{watch: func(context.Context) (vm.State, <-chan vm.Event) {
		ch := make(chan vm.Event, 1)
		ch <- unknownEvent{}
		close(ch)
		return vm.Running, ch
	}})
	for i := range 2000 {
		sub, err := c.Events(context.Background())
		if err != nil {
			t.Fatalf("iteration %d: Events: %v", i, err)
		}
		for range sub.Events() {
		}
		if sub.Err() == nil {
			t.Fatalf("iteration %d: Err = nil after Events was closed by a broken stream", i)
		}
	}
}

// unencodableEvent is an event whose JSON encoding fails.
type unencodableEvent struct{}

func (unencodableEvent) EventType() string { return "progress" }

func (unencodableEvent) MarshalJSON() ([]byte, error) { return nil, errors.New("cannot encode") }

func TestEncodeFailureDoesNotLookLikeACleanEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := serve(t, &backend{watch: func(context.Context) (vm.State, <-chan vm.Event) {
			ch := make(chan vm.Event, 2)
			ch <- unencodableEvent{}
			ch <- vm.Progress{Stage: vm.StageStartingVM}
			close(ch)
			return vm.Starting, ch
		}})

		sub, err := c.Events(context.Background())
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if got := collect(sub.Events()); len(got) != 0 {
			t.Errorf("events = %#v, want none", got)
		}
		if err := sub.Err(); err == nil {
			t.Error("Err = nil, want an error for a stream the agent aborted")
		}
	})
}

func TestEventsDeliversStateThenEventsUntilTheAgentEndsTheStream(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		events := []vm.Event{
			vm.Progress{Stage: vm.StageWaitingForSSH},
			vm.StateChanged{From: vm.Starting, To: vm.Running},
		}
		c := serve(t, &backend{watch: func(context.Context) (vm.State, <-chan vm.Event) {
			ch := make(chan vm.Event, len(events))
			for _, ev := range events {
				ch <- ev
			}
			close(ch)
			return vm.Starting, ch
		}})

		sub, err := c.Events(context.Background())
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if sub.State() != vm.Starting {
			t.Errorf("State = %v, want %v", sub.State(), vm.Starting)
		}
		if got := collect(sub.Events()); !reflect.DeepEqual(got, events) {
			t.Errorf("events = %#v, want %#v", got, events)
		}
		if err := sub.Err(); err != nil {
			t.Errorf("Err = %v, want nil after the agent ended the stream", err)
		}
	})
}
