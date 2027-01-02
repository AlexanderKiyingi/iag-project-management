package realtime

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const redisChannelPrefix = "pm:ws:"

// RedisBridge relays workspace pushes to the other instances. The publishing
// instance delivers to its own sockets directly (Deliver), so a Redis outage
// costs only the other instances' viewers, never this one's; its own relayed
// copy is recognised by origin and dropped.
type RedisBridge struct {
	client *redis.Client
	origin string
	// deliver hands a relayed push to this instance's sockets. hub.Broadcast in
	// production; swapped in tests.
	deliver func(userID string, push WorkspacePush)
}

func NewRedisBridge(client *redis.Client, hub *Hub) *RedisBridge {
	return &RedisBridge{client: client, origin: uuid.NewString(), deliver: hub.Broadcast}
}

// relayedPush is the wire form: a WorkspacePush plus the publishing instance.
// The push fields stay at the top level so an instance running the previous
// build (which decodes the payload as a bare WorkspacePush) still reads it
// during a rolling deploy; it ignores origin.
type relayedPush struct {
	WorkspacePush
	Origin string `json:"origin,omitempty"`
}

// Publish announces a push to the other instances. It does not deliver
// locally; callers deliver to this instance's sockets themselves first.
func (b *RedisBridge) Publish(ctx context.Context, userID string, push WorkspacePush) error {
	payload, err := json.Marshal(relayedPush{WorkspacePush: push, Origin: b.origin})
	if err != nil {
		return err
	}
	return b.client.Publish(ctx, redisChannelPrefix+userID, payload).Err()
}

func (b *RedisBridge) RunSubscriber(ctx context.Context) {
	pubsub := b.client.PSubscribe(ctx, redisChannelPrefix+"*")
	defer pubsub.Close()

	ch := pubsub.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			b.handle(msg.Channel, msg.Payload)
		}
	}
}

// handle delivers one relayed push unless this instance published it (it was
// already delivered locally). A payload without origin comes from an instance
// on the previous build, which delivered only through Redis, so it is
// delivered here.
func (b *RedisBridge) handle(channel, payload string) {
	if len(channel) <= len(redisChannelPrefix) {
		return
	}
	userID := channel[len(redisChannelPrefix):]
	var msg relayedPush
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		slog.Debug("redis ws payload", "err", err)
		return
	}
	if msg.Origin == b.origin {
		return
	}
	b.deliver(userID, msg.WorkspacePush)
}
