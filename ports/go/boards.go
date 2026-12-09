package main

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/snowflake/v2"
)

type board struct {
	key, label, title       string
	channel                 snowflake.ID
	emoji                   string
	threshold, other, color int
	excluded                []string
}

func (c config) boards() [2]board {
	star, shame := c.Starboard, c.WallOfShame
	return [2]board{
		{key: "onphone", label: "starboard", title: "OnPhone Leaderboard", channel: snowflake.ID(star.Channel),
			emoji: firstNonempty(star.OnPhoneEmoji, star.Emoji), threshold: star.OnPhoneThreshold, other: star.OtherThreshold,
			color: 0x1f8b4c, excluded: star.Excluded},
		{key: "ban", label: "wall of shame", title: "Wall of Shame Leaderboard", channel: snowflake.ID(shame.Channel),
			emoji: firstNonempty(shame.BanEmoji, shame.Emoji), threshold: shame.BanThreshold, color: 0x992d22},
	}
}

func firstNonempty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

type boardAction int

const (
	addReaction boardAction = iota
	removeReaction
	clearReactions
	clearEmoji
	deleteMessage
)

type boardEvent struct {
	kind                    boardAction
	guild, channel, message snowflake.ID
	user                    snowflake.ID
	emoji                   discord.Emoji
	botUser                 bool
}

func reactionEvent(kind boardAction, guild *snowflake.ID, channel, message snowflake.ID, emoji discord.PartialEmoji) boardEvent {
	return boardEvent{kind: kind, guild: idOrZero(guild), channel: channel, message: message, emoji: fromPartial(emoji)}
}

// Disgo dispatches listeners on the gateway goroutine in arrival order, and
// these handlers queue board events for the worker in that same order.
func (b *bot) reactionAdd(event *events.MessageReactionAdd) {
	if event.Member == nil {
		return
	}
	e := reactionEvent(addReaction, event.GuildID, event.ChannelID, event.MessageID, event.Emoji)
	e.user, e.botUser = event.UserID, event.Member.User.Bot
	b.enqueueBoardEvent(e)
}

func (b *bot) reactionRemove(event *events.MessageReactionRemove) {
	e := reactionEvent(removeReaction, event.GuildID, event.ChannelID, event.MessageID, event.Emoji)
	e.user = event.UserID
	b.enqueueBoardEvent(e)
}

func (b *bot) reactionRemoveAll(event *events.MessageReactionRemoveAll) {
	b.enqueueBoardEvent(reactionEvent(clearReactions, event.GuildID, event.ChannelID, event.MessageID, discord.PartialEmoji{}))
}

func (b *bot) reactionRemoveEmoji(event *events.MessageReactionRemoveEmoji) {
	b.enqueueBoardEvent(reactionEvent(clearEmoji, event.GuildID, event.ChannelID, event.MessageID, event.Emoji))
}

func (b *bot) messageDelete(event *events.MessageDelete) {
	b.recent.forget(event.MessageID)
	if event.Message.ID != 0 {
		go b.captureDeleted(event.Message)
	}
	b.enqueueBoardEvent(boardEvent{kind: deleteMessage, message: event.MessageID})
}

// messageDeleteBulk replaces Disgo's bulk handler, which reports each message
// as a single delete. Python's snipe ignores bulk deletes, so this one only
// evicts the cache and updates the boards.
func (b *bot) messageDeleteBulk(client *disgobot.Client, _ int, _ int, event gateway.EventMessageDeleteBulk) {
	for _, id := range event.IDs {
		client.Caches.RemoveMessage(event.ChannelID, id)
		b.recent.forget(id)
	}
	for _, id := range event.IDs {
		b.enqueueBoardEvent(boardEvent{kind: deleteMessage, message: id})
	}
}

func (b *bot) enqueueBoardEvent(event boardEvent) {
	b.boardQueueMu.Lock()
	defer b.boardQueueMu.Unlock()
	if b.boardEvents != nil {
		b.boardEvents <- event
	}
}

func fromPartial(p discord.PartialEmoji) discord.Emoji {
	emoji := discord.Emoji{ID: idOrZero(p.ID), Animated: p.Animated}
	if p.Name != nil {
		emoji.Name = *p.Name
	}
	return emoji
}

// emojiText formats an emoji the way it appears in message content.
func emojiText(e discord.Emoji) string {
	if e.ID == 0 {
		return e.Name
	}
	return e.Mention()
}

// emojiAPIName formats an emoji for the reaction endpoints. Disgo puts it in
// the URL path as is, so escape unicode emoji such as #️⃣.
func emojiAPIName(e discord.Emoji) string {
	if e.ID == 0 {
		return url.PathEscape(e.Name)
	}
	return e.Reaction()
}

type postKey struct {
	board   string
	message uint64
}

func (b *bot) threshold(board board, e discord.Emoji) (int, bool) {
	emoji := emojiText(e)
	if slices.Contains(board.excluded, emoji) {
		return 0, false
	}
	if emoji == board.emoji {
		return board.threshold, true
	}
	if board.key != "onphone" {
		return 0, false
	}
	if e.ID == 0 || b.emojiUsable(e.ID) {
		return board.other, true
	}
	return 0, false
}

// emojiUsable mirrors discord.py's Emoji.is_usable for a custom emoji in any cached guild.
func (b *bot) emojiUsable(id snowflake.ID) bool {
	caches := b.client.Caches
	for guild := range caches.Guilds() {
		emoji, ok := caches.Emoji(guild.ID, id)
		if !ok {
			continue
		}
		if !emoji.Available {
			return false
		}
		if len(emoji.Roles) == 0 {
			return true
		}
		self, ok := caches.SelfMember(guild.ID)
		return ok && slices.ContainsFunc(self.RoleIDs, func(role snowflake.ID) bool {
			return slices.Contains(emoji.Roles, role)
		})
	}
	return false
}

func (b *bot) handleBoardEvent(event boardEvent) {
	for _, brd := range b.cfg.boards() {
		if err := b.applyBoardEvent(brd, event); err != nil {
			report(err)
		}
	}
}

func (b *bot) post(brd board, message uint64) *boardPost {
	if post, ok := b.boardFallback[postKey{brd.key, message}]; ok {
		return &post
	}
	if b.store == nil {
		return nil
	}
	post, err := b.store.getPost(brd.key, message)
	report(err)
	return post
}

func (b *bot) dropPost(brd board, message uint64, post *boardPost) error {
	if post == nil {
		return nil
	}
	err := b.client.Rest.DeleteMessage(snowflake.ID(post.Channel), snowflake.ID(post.ID))
	if err != nil && restStatus(err) != http.StatusNotFound {
		return err
	}
	delete(b.boardFallback, postKey{brd.key, message})
	if b.store != nil {
		return b.store.deletePost(brd.key, message)
	}
	return nil
}

func (b *bot) applyBoardEvent(brd board, event boardEvent) error {
	msg := uint64(event.message)
	if msg == 0 {
		return nil
	}
	primary := emojiText(event.emoji) == brd.emoji
	switch event.kind {
	case deleteMessage:
		if b.store != nil {
			report(b.store.forgetMessage(brd.key, msg))
		}
		return b.dropPost(brd, msg, b.post(brd, msg))
	case clearReactions:
		if b.store != nil {
			report(b.store.removeReactions(brd.key, msg, nil))
		}
		return b.dropPost(brd, msg, b.post(brd, msg))
	case removeReaction:
		if b.store != nil && primary {
			user := uint64(event.user)
			report(b.store.removeReactions(brd.key, msg, &user))
		}
	case clearEmoji:
		if b.store != nil && primary {
			report(b.store.removeReactions(brd.key, msg, nil))
		}
	}
	if event.guild == 0 || event.channel == brd.channel {
		return nil
	}
	threshold, qualifies := b.threshold(brd, event.emoji)
	if !qualifies && (event.kind != addReaction || !primary) {
		return nil
	}
	post := b.post(brd, msg)
	if event.kind != addReaction && post == nil {
		return nil
	}
	if event.kind == addReaction {
		nsfw, err := b.nsfw(event.channel)
		if err != nil || nsfw {
			return err
		}
	}
	source, err := b.client.Rest.GetMessage(event.channel, event.message)
	if err != nil {
		return err
	}
	source.GuildID = &event.guild
	var author *uint64
	if !source.Author.Bot {
		id := uint64(source.Author.ID)
		author = &id
	}
	if event.kind == addReaction {
		reaction := findReaction(source, event.emoji)
		if reaction == nil {
			return nil
		}
		if b.store != nil && primary && !event.botUser && source.Author.ID != event.user {
			report(b.store.addReaction(brd.key, uint64(event.guild), msg, author, uint64(event.user)))
		}
		if !qualifies || reaction.Count < threshold {
			return nil
		}
	}
	title := b.boardTitle(brd, source)
	if title == "" {
		return b.dropPost(brd, msg, post)
	}
	if post != nil {
		_, err = b.client.Rest.UpdateMessage(snowflake.ID(post.Channel), snowflake.ID(post.ID), discord.MessageUpdate{Content: &title})
		return err
	}
	return b.createPost(brd, source, event.emoji, title, author)
}

func (b *bot) channel(id snowflake.ID) (discord.Channel, error) {
	if channel, ok := b.client.Caches.Channel(id); ok {
		return channel, nil
	}
	return b.client.Rest.GetChannel(id)
}

// nsfw reports whether a channel, or a thread's parent, is age-restricted.
func (b *bot) nsfw(id snowflake.ID) (bool, error) {
	channel, err := b.channel(id)
	if err != nil {
		return false, err
	}
	if thread, ok := channel.(discord.GuildThread); ok {
		if channel, err = b.channel(*thread.ParentID()); err != nil {
			return false, err
		}
	}
	switch c := channel.(type) {
	case interface{ NSFW() bool }:
		return c.NSFW(), nil
	case discord.GuildForumChannel:
		return c.NSFW, nil
	case discord.GuildMediaChannel:
		return c.NSFW, nil
	}
	return false, nil
}

func findReaction(m *discord.Message, emoji discord.Emoji) *discord.MessageReaction {
	for i, r := range m.Reactions {
		if emojiText(r.Emoji) == emojiText(emoji) {
			return &m.Reactions[i]
		}
	}
	return nil
}

func (b *bot) boardTitle(brd board, m *discord.Message) string {
	var counts []string
	for _, reaction := range m.Reactions {
		if threshold, ok := b.threshold(brd, reaction.Emoji); ok && reaction.Count >= threshold {
			counts = append(counts, fmt.Sprintf("%s x **%d**", emojiText(reaction.Emoji), reaction.Count))
		}
	}
	if len(counts) == 0 {
		return ""
	}
	return strings.Join(counts, " ") + " |<#" + m.ChannelID.String() + ">"
}

func imageURL(m *discord.Message) string {
	for _, attachment := range m.Attachments {
		path, _, _ := strings.Cut(attachment.URL, "?")
		for _, ext := range []string{".png", ".jpeg", ".jpg", ".gif", ".webp"} {
			if strings.HasSuffix(path, ext) {
				return attachment.URL
			}
		}
	}
	return ""
}

func (b *bot) createPost(brd board, source *discord.Message, emoji discord.Emoji, title string, author *uint64) error {
	rest := b.client.Rest
	name, avatar := messageAuthor(*source)
	embeds := []discord.Embed{{Description: source.Content, Color: brd.color, Author: &discord.EmbedAuthor{Name: name, IconURL: avatar}}}
	if url := imageURL(source); url != "" {
		embeds[0].Image = &discord.EmbedResource{URL: url}
	}
	guild := idOrZero(source.GuildID)
	buttons := []discord.InteractiveComponent{discord.NewLinkButton("Jump", jump(guild, source.ChannelID, source.ID))}
	if ref := source.MessageReference; source.Type == discord.MessageTypeReply && ref != nil {
		channel, refGuild := source.ChannelID, guild
		if ref.ChannelID != nil {
			channel = *ref.ChannelID
		}
		if ref.GuildID != nil {
			refGuild = *ref.GuildID
		}
		buttons = append(buttons, discord.NewLinkButton("Context", jump(refGuild, channel, idOrZero(ref.MessageID))))
		reply := source.ReferencedMessage
		if reply == nil && ref.MessageID != nil {
			var err error
			reply, err = rest.GetMessage(channel, *ref.MessageID)
			report(err)
		}
		if reply != nil {
			if url := imageURL(reply); url != "" {
				embeds = append(embeds, discord.Embed{Title: "Reply to this message:", Description: reply.Content,
					Color: brd.color, Image: &discord.EmbedResource{URL: url}})
			} else if reply.Content != "" {
				embeds[0].Fields = []discord.EmbedField{{Name: "Reply to the message:", Value: reply.Content}}
			}
		}
	}
	payload := discord.MessageCreate{Content: title, Embeds: embeds, Components: []discord.LayoutComponent{discord.NewActionRow(buttons...)}}
	result, err := rest.CreateMessage(brd.channel, payload)
	channel := brd.channel
	if err != nil {
		report(err)
		channel = source.ChannelID
		label := brd.label
		if brd.key == "ban" {
			label = "wall-of-shame"
		}
		payload.Embeds = append(embeds, discord.Embed{
			Description: fmt.Sprintf("I would love to %s your message but I don't have access to that channel. Please %s my petition", label, brd.emoji),
			Color:       0xf1c40f, Image: &discord.EmbedResource{URL: "https://media1.tenor.com/m/zdkG7NnnREoAAAAd/propaganda.gif"},
		})
		result, err = rest.CreateMessage(channel, payload)
		if err != nil {
			return err
		}
	}
	msg := uint64(source.ID)
	post := boardPost{uint64(result.ID), uint64(channel), emojiText(emoji)}
	if b.store == nil {
		b.boardFallback[postKey{brd.key, msg}] = post
	} else if err := b.store.publish(brd.key, uint64(guild), msg, author, post); err != nil {
		report(err)
		b.boardFallback[postKey{brd.key, msg}] = post
	}
	return rest.AddReaction(channel, result.ID, emojiAPIName(emoji))
}
