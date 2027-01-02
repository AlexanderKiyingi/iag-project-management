package realtime

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

type delivered struct {
	mu   sync.Mutex
	got  []string // userID|type
	seen chan struct{}
}

func newDelivered() *delivered { return &delivered{seen: make(chan struct{}, 16)} }

func (d *delivered) fn(userID string, push WorkspacePush) {
	d.mu.Lock()
	d.got = append(d.got, userID+"|"+push.Type)
	d.mu.Unlock()
	d.seen <- struct{}{}
}

func (d *delivered) list() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.got...)
}

func testBridge(client *redis.Client, origin string, d *delivered) *RedisBridge {
	return &RedisBridge{client: client, origin: origin, deliver: d.fn}
}

func TestHandleSkipsOwnOrigin(t *testing.T) {
	d := newDelivered()
	b := testBridge(nil, "me", d)
	push := WorkspacePush{Type: "workspace", Data: json.RawMessage(`{}`), Version: 3}

	own, _ := json.Marshal(relayedPush{WorkspacePush: push, Origin: "me"})
	b.handle(redisChannelPrefix+"u1", string(own))

	other, _ := json.Marshal(relayedPush{WorkspacePush: push, Origin: "them"})
	b.handle(redisChannelPrefix+"u2", string(other))

	// Previous build: bare WorkspacePush, no origin. Must still be delivered.
	legacy, _ := json.Marshal(push)
	b.handle(redisChannelPrefix+"u3", string(legacy))

	b.handle(redisChannelPrefix+"u4", "not json")
	b.handle(redisChannelPrefix, string(other))

	got := d.list()
	want := []string{"u2|workspace", "u3|workspace"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("delivered %v, want %v", got, want)
	}
}

// The relayed form must still decode as a bare WorkspacePush, which is how an
// instance on the previous build reads it during a rolling deploy.
func TestRelayedPushDecodesAsWorkspacePush(t *testing.T) {
	in := WorkspacePush{Type: "workspace", Data: json.RawMessage(`{"a":1}`), Version: 7}
	raw, err := json.Marshal(relayedPush{WorkspacePush: in, Origin: "x"})
	if err != nil {
		t.Fatal(err)
	}
	var out WorkspacePush
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Type != in.Type || out.Version != in.Version || string(out.Data) != string(in.Data) {
		t.Fatalf("decoded %+v from %s", out, raw)
	}
}

// Two instances on one Redis: a push published by A reaches B's sockets and is
// not delivered a second time on A. Needs REDIS_TEST_URL.
func TestRedisBridgeCrossInstance(t *testing.T) {
	url := os.Getenv("REDIS_TEST_URL")
	if url == "" {
		t.Skip("REDIS_TEST_URL not set")
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(opt)
	defer client.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	da, db := newDelivered(), newDelivered()
	a := testBridge(client, "a", da)
	b := testBridge(client, "b", db)
	go a.RunSubscriber(ctx)
	go b.RunSubscriber(ctx)

	// PSubscribe is asynchronous: probe each way until both subscriptions are
	// live, then start from empty.
	waitLive := func(from *RedisBridge, to *delivered) {
		deadline := time.Now().Add(5 * time.Second)
		for {
			_ = from.Publish(ctx, "probe", WorkspacePush{Type: "probe"})
			select {
			case <-to.seen:
				return
			case <-time.After(50 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				t.Fatal("subscriber never became live")
			}
		}
	}
	waitLive(a, db)
	waitLive(b, da)
	time.Sleep(200 * time.Millisecond) // let extra probes land
	for _, d := range []*delivered{da, db} {
		d.mu.Lock()
		d.got = nil
		d.mu.Unlock()
		for len(d.seen) > 0 {
			<-d.seen
		}
	}

	if err := a.Publish(ctx, "viewer-1", WorkspacePush{Type: "workspace", Data: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-db.seen:
	case <-time.After(5 * time.Second):
		t.Fatal("instance B never received A's push")
	}
	// Give A's own copy time to arrive and be dropped.
	time.Sleep(200 * time.Millisecond)
	if got := da.list(); len(got) != 0 {
		t.Fatalf("publisher redelivered its own push: %v", got)
	}
	if got := db.list(); len(got) != 1 || got[0] != "viewer-1|workspace" {
		t.Fatalf("B delivered %v", got)
	}
}

// A publish that Redis refuses returns an error (the caller logs it); local
// delivery is the caller's and does not depend on it.
func TestPublishErrorSurfaces(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond, MaxRetries: -1})
	defer client.Close()
	b := testBridge(client, "a", newDelivered())
	if err := b.Publish(context.Background(), "u", WorkspacePush{Type: "workspace"}); err == nil {
		t.Fatal("publish to a dead Redis returned nil")
	}
}
