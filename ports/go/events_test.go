package main

import (
	"encoding/json"
	"testing"

	dg "github.com/bwmarrin/discordgo"
)

func TestGatewayHandlersQueueInOrder(t *testing.T) {
	b := &bot{boardEvents: make(chan boardEvent, 16)}
	reaction := func(message string) *dg.MessageReaction {
		return &dg.MessageReaction{MessageID: message, ChannelID: "2", GuildID: "3", UserID: "4", Emoji: dg.Emoji{Name: "⭐"}}
	}
	raw, _ := json.Marshal(reaction("14"))

	b.reactionAdd(nil, &dg.MessageReactionAdd{MessageReaction: reaction("10"), Member: &dg.Member{User: &dg.User{Bot: true}}})
	b.reactionAdd(nil, &dg.MessageReactionAdd{MessageReaction: reaction("99")}) // no member: ignored
	b.reactionRemove(nil, &dg.MessageReactionRemove{MessageReaction: reaction("11")})
	b.reactionRemoveAll(nil, &dg.MessageReactionRemoveAll{MessageReaction: reaction("12")})
	b.reactionRemoveEmoji(nil, &dg.Event{Type: "MESSAGE_REACTION_ADD", RawData: raw}) // typed handler owns this
	b.reactionRemoveEmoji(nil, &dg.Event{Type: "MESSAGE_REACTION_REMOVE_EMOJI", RawData: raw})
	b.messageDelete(nil, &dg.MessageDelete{Message: &dg.Message{ID: "15"}})
	b.messageDeleteBulk(nil, &dg.MessageDeleteBulk{Messages: []string{"16", "17"}})
	close(b.boardEvents)

	want := []struct {
		kind    boardAction
		message string
	}{{addReaction, "10"}, {removeReaction, "11"}, {clearReactions, "12"}, {clearEmoji, "14"},
		{deleteMessage, "15"}, {deleteMessage, "16"}, {deleteMessage, "17"}}
	var got []boardEvent
	for event := range b.boardEvents {
		got = append(got, event)
	}
	if len(got) != len(want) {
		t.Fatalf("queued %d events, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].kind != w.kind || got[i].reaction.MessageID != w.message {
			t.Errorf("event %d = %v/%s, want %v/%s", i, got[i].kind, got[i].reaction.MessageID, w.kind, w.message)
		}
	}
	if !got[0].botUser || got[3].reaction.Emoji.Name != "⭐" || got[3].reaction.GuildID != "3" {
		t.Errorf("event payload lost: %+v %+v", got[0], got[3])
	}
}

func TestEnqueueAfterShutdownIsDropped(t *testing.T) {
	b := &bot{}
	b.messageDelete(nil, &dg.MessageDelete{Message: &dg.Message{ID: "1"}}) // must not block or panic
}

func TestEmojiUsable(t *testing.T) {
	state := dg.NewState()
	state.User = &dg.User{ID: "100"}
	guild := &dg.Guild{ID: "1", Emojis: []*dg.Emoji{
		{ID: "open", Available: true},
		{ID: "gated", Available: true, Roles: []string{"r1"}},
		{ID: "locked", Available: true, Roles: []string{"r2"}},
		{ID: "gone", Available: false},
	}, Members: []*dg.Member{{User: &dg.User{ID: "100"}, Roles: []string{"r1"}}}}
	if err := state.GuildAdd(guild); err != nil {
		t.Fatal(err)
	}
	b := &bot{session: &dg.Session{State: state}}
	for id, want := range map[string]bool{"open": true, "gated": true, "locked": false, "gone": false, "missing": false} {
		if got := b.emojiUsable(id); got != want {
			t.Errorf("emojiUsable(%q) = %v, want %v", id, got, want)
		}
	}
	brd := board{key: "onphone", emoji: "⭐", threshold: 3, other: 5}
	if n, ok := b.threshold(brd, &dg.Emoji{Name: "x", ID: "gated"}); !ok || n != 5 {
		t.Errorf("threshold(gated) = %d, %v", n, ok)
	}
	if _, ok := b.threshold(brd, &dg.Emoji{Name: "x", ID: "locked"}); ok {
		t.Error("locked emoji should not qualify")
	}
}
