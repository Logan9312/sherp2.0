package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Logan9312/sherp2.0/ports/shared"
	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func TestGatewayListenersQueueInOrder(t *testing.T) {
	caches := cache.New(cache.WithCaches(cache.FlagMessages))
	b := &bot{boardEvents: make(chan boardEvent, 16), recent: recentMessages{caches: caches}}
	client := &disgobot.Client{Caches: caches}
	guild, star := snowflake.ID(3), "⭐"
	reaction := func(message snowflake.ID) *events.GenericReaction {
		return &events.GenericReaction{MessageID: message, ChannelID: 2, GuildID: &guild, UserID: 4, Emoji: discord.PartialEmoji{Name: &star}}
	}

	b.reactionAdd(&events.MessageReactionAdd{GenericReaction: reaction(10), Member: &discord.Member{User: discord.User{Bot: true}}})
	b.reactionAdd(&events.MessageReactionAdd{GenericReaction: reaction(99)}) // no member: ignored
	b.reactionRemove(&events.MessageReactionRemove{GenericReaction: reaction(11)})
	b.reactionRemoveAll(&events.MessageReactionRemoveAll{MessageID: 12, ChannelID: 2, GuildID: &guild})
	b.reactionRemoveEmoji(&events.MessageReactionRemoveEmoji{MessageID: 14, ChannelID: 2, GuildID: &guild, Emoji: discord.PartialEmoji{Name: &star}})
	b.messageDelete(&events.MessageDelete{GenericMessage: &events.GenericMessage{MessageID: 15}})
	b.messageDeleteBulk(client, 0, 0, gateway.EventMessageDeleteBulk{IDs: []snowflake.ID{16, 17}, ChannelID: 2})
	close(b.boardEvents)

	want := []struct {
		kind    boardAction
		message snowflake.ID
	}{{addReaction, 10}, {removeReaction, 11}, {clearReactions, 12}, {clearEmoji, 14},
		{deleteMessage, 15}, {deleteMessage, 16}, {deleteMessage, 17}}
	var got []boardEvent
	for event := range b.boardEvents {
		got = append(got, event)
	}
	if len(got) != len(want) {
		t.Fatalf("queued %d events, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].kind != w.kind || got[i].message != w.message {
			t.Errorf("event %d = %v/%s, want %v/%s", i, got[i].kind, got[i].message, w.kind, w.message)
		}
	}
	if !got[0].botUser || got[3].emoji.Name != star || got[3].guild != guild {
		t.Errorf("event payload lost: %+v %+v", got[0], got[3])
	}
}

func TestBulkDeleteSkipsSnipe(t *testing.T) {
	caches := cache.New(cache.WithCaches(cache.FlagMessages))
	b := &bot{boardEvents: make(chan boardEvent, 4), recent: recentMessages{caches: caches}}
	caches.AddMessage(discord.Message{ID: 16, ChannelID: 2, Author: discord.User{ID: 5}})
	b.messageDeleteBulk(&disgobot.Client{Caches: caches}, 0, 0, gateway.EventMessageDeleteBulk{IDs: []snowflake.ID{16}, ChannelID: 2})
	if _, ok := caches.Message(2, 16); ok {
		t.Error("bulk delete should evict the cached message")
	}
	if len(b.deleted) != 0 {
		t.Error("bulk delete should not be sniped")
	}
}

func TestEnqueueAfterShutdownIsDropped(t *testing.T) {
	b := &bot{}
	b.messageDelete(&events.MessageDelete{GenericMessage: &events.GenericMessage{MessageID: 1}}) // must not block or panic
}

func TestMessageCacheKeepsNewest(t *testing.T) {
	var recent recentMessages
	caches := cache.New(cache.WithCaches(cache.FlagMessages), cache.WithMessageCachePolicy(recent.admit))
	recent.caches = caches
	for id := range snowflake.ID(maxCachedMessages + 5) {
		caches.AddMessage(discord.Message{ID: id + 1, ChannelID: snowflake.ID(id%3 + 1)})
	}
	caches.AddMessage(discord.Message{ID: maxCachedMessages + 5, ChannelID: maxCachedMessages%3 + 2, Content: "edited"})
	if n := caches.MessagesAllLen(); n != maxCachedMessages {
		t.Errorf("cached %d messages, want %d", n, maxCachedMessages)
	}
	if _, ok := caches.Message(1, 1); ok {
		t.Error("oldest message should be evicted")
	}
}

func TestEmojiUsable(t *testing.T) {
	caches := cache.New(cache.WithCaches(cache.FlagGuilds, cache.FlagEmojis, cache.FlagMembers))
	caches.SetSelfUser(discord.OAuth2User{User: discord.User{ID: 100}})
	caches.AddGuild(discord.CacheGuild{Guild: discord.Guild{ID: 1}})
	for _, emoji := range []discord.Emoji{
		{ID: 11, Available: true},
		{ID: 12, Available: true, Roles: []snowflake.ID{21}},
		{ID: 13, Available: true, Roles: []snowflake.ID{22}},
		{ID: 14, Available: false},
	} {
		emoji.GuildID = 1
		caches.AddEmoji(emoji)
	}
	caches.AddMember(discord.Member{GuildID: 1, User: discord.User{ID: 100}, RoleIDs: []snowflake.ID{21}})
	b := &bot{client: &disgobot.Client{Caches: caches}}
	for id, want := range map[snowflake.ID]bool{11: true, 12: true, 13: false, 14: false, 15: false} {
		if got := b.emojiUsable(id); got != want {
			t.Errorf("emojiUsable(%d) = %v, want %v", id, got, want)
		}
	}
	brd := board{key: "onphone", emoji: "⭐", threshold: 3, other: 5}
	if n, ok := b.threshold(brd, discord.Emoji{Name: "x", ID: 12}); !ok || n != 5 {
		t.Errorf("threshold(gated) = %d, %v", n, ok)
	}
	if _, ok := b.threshold(brd, discord.Emoji{Name: "x", ID: 13}); ok {
		t.Error("locked emoji should not qualify")
	}
	if got := emojiText(discord.Emoji{Name: "ban", ID: 939740396286791741}); got != "<:ban:939740396286791741>" {
		t.Errorf("emojiText = %q", got)
	}
}

// Disgo's builders must send the same command schema as the shared manifest.
func TestManifestRoundTrips(t *testing.T) {
	content, err := shared.Files.ReadFile("commands.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string][]any
	var decoded registration
	if err := json.Unmarshal(content, &manifest); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(content, &decoded); err != nil {
		t.Fatal(err)
	}
	for scope, commands := range map[string][]slashCommand{"guild": decoded.Guild, "global": decoded.Global} {
		encoded, err := json.Marshal(commands)
		if err != nil {
			t.Fatal(err)
		}
		var got []any
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if want := dropEmpty(manifest[scope]); !reflect.DeepEqual(dropEmpty(got), want) {
			t.Errorf("%s commands changed:\n got %s\nwant %v", scope, encoded, want)
		}
	}
}

// dropEmpty removes empty lists and false flags, which Disgo omits.
func dropEmpty(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, item := range v {
			if list, ok := item.([]any); ok && len(list) == 0 || item == false {
				continue
			}
			out[key] = dropEmpty(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = dropEmpty(item)
		}
		return out
	}
	return value
}

// Feed Discord's documented payloads through Disgo's own decoders, cache and
// dispatch, as the gateway would.
func TestDisgoPipelineQueuesBoardEventsInGatewayOrder(t *testing.T) {
	b := newBot(config{}, &data{}, nil, offlineHTTP())
	if err := b.connect(offlineToken); err != nil {
		t.Fatal(err)
	}
	frames := []struct {
		kind    gateway.EventType
		payload string
	}{
		{gateway.EventTypeMessageCreate, `{"id":"20","channel_id":"2","guild_id":"3","author":{"id":"5","username":"a"},"content":"hello","type":0}`},
		{gateway.EventTypeMessageCreate, `{"id":"21","channel_id":"2","guild_id":"3","author":{"id":"5","username":"a"},"content":"purged","type":0}`},
		{gateway.EventTypeMessageReactionAdd, `{"user_id":"4","channel_id":"2","message_id":"20","guild_id":"3","member":{"user":{"id":"4","username":"r"},"roles":[]},"emoji":{"id":null,"name":"⭐"},"burst":false,"type":0}`},
		{gateway.EventTypeMessageReactionRemoveEmoji, `{"channel_id":"2","guild_id":"3","message_id":"20","emoji":{"id":null,"name":"⭐"}}`},
		{gateway.EventTypeMessageReactionRemove, `{"user_id":"4","channel_id":"2","message_id":"20","guild_id":"3","emoji":{"id":null,"name":"⭐"},"burst":false,"type":0}`},
		{gateway.EventTypeMessageDeleteBulk, `{"ids":["21"],"channel_id":"2","guild_id":"3"}`},
		{gateway.EventTypeMessageDelete, `{"id":"20","channel_id":"2","guild_id":"3"}`},
	}
	for seq, frame := range frames {
		event, err := gateway.UnmarshalEventData([]byte(frame.payload), frame.kind)
		if err != nil {
			t.Fatalf("%s: %v", frame.kind, err)
		}
		b.client.EventManager.HandleGatewayEvent(b.client.Gateway, frame.kind, seq, event)
	}
	close(b.boardEvents)
	var got []boardEvent
	for event := range b.boardEvents {
		got = append(got, event)
	}
	want := []boardAction{addReaction, clearEmoji, removeReaction, deleteMessage, deleteMessage}
	if len(got) != len(want) {
		t.Fatalf("queued %+v", got)
	}
	for i, kind := range want {
		if got[i].kind != kind {
			t.Errorf("event %d = %v, want %v", i, got[i].kind, kind)
		}
	}
	if got[1].emoji.Name != "⭐" || got[3].message != 21 || got[4].message != 20 {
		t.Errorf("event payload lost: %+v", got)
	}
	if n := b.client.Caches.MessagesAllLen(); n != 0 {
		t.Errorf("deleted messages still cached: %d", n)
	}
	if len(b.recent.order) != 0 {
		t.Errorf("deleted messages still tracked: %v", b.recent.order)
	}
}

func TestRouterDispatchesSlashCommands(t *testing.T) {
	d := &data{commands: map[string]string{"?java": "static java"}, photos: map[string]photo{"java": {Title: "photo"}}}
	b := newBot(config{}, d, nil, offlineHTTP())
	if err := b.connect(offlineToken); err != nil {
		t.Fatal(err)
	}
	router := b.router()
	for _, tc := range []struct{ data, want string }{
		{`{"id":"1","name":"java","type":1}`, "static java"},
		{`{"id":"1","name":"course","type":1,"options":[{"name":"prereq","type":1,"options":[
			{"name":"department","type":3,"value":" cmput "},{"name":"course","type":3,"value":"174"}]}]}`, "Could not find **CMPUT**"},
		{`{"id":"1","name":"kattis","type":1,"options":[{"name":"rank","type":1,"options":[]}]}`, "https://open.kattis.com/ranklist"},
	} {
		interaction, err := discord.UnmarshalInteraction([]byte(`{"id":"9","application_id":"123456789","type":2,"token":"t","version":1,
			"channel":{"id":"2","type":0},"user":{"id":"4","username":"u"},"data":` + tc.data + `}`))
		if err != nil {
			t.Fatal(err)
		}
		replies := make(chan string, 1)
		router.OnEvent(&events.InteractionCreate{
			GenericEvent: events.NewGenericEvent(b.client, 0, 0), Interaction: interaction,
			Respond: func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				replies <- data.(discord.MessageCreate).Content
				return nil
			},
		})
		if got := <-replies; got != tc.want {
			t.Errorf("%s replied %q, want %q", tc.data, got, tc.want)
		}
	}
}

func TestEmojiAPINameEscapesUnicode(t *testing.T) {
	for _, tc := range []struct {
		emoji discord.Emoji
		want  string
	}{
		{discord.Emoji{Name: "#️⃣"}, "%23%EF%B8%8F%E2%83%A3"},
		{discord.Emoji{Name: "ban", ID: 939}, "ban:939"},
	} {
		if got := emojiAPIName(tc.emoji); got != tc.want {
			t.Errorf("emojiAPIName(%q) = %q, want %q", tc.emoji.Name, got, tc.want)
		}
	}
}
