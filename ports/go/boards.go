package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	dg "github.com/bwmarrin/discordgo"
)

type board struct {
	key, label, title       string
	channel, emoji          string
	threshold, other, color int
	excluded                []string
}

func (c config) boards() [2]board {
	star, shame := c.Starboard, c.WallOfShame
	return [2]board{
		{key: "onphone", label: "starboard", title: "OnPhone Leaderboard", channel: formatID(star.Channel),
			emoji: firstNonempty(star.OnPhoneEmoji, star.Emoji), threshold: star.OnPhoneThreshold, other: star.OtherThreshold,
			color: 0x1f8b4c, excluded: star.Excluded},
		{key: "ban", label: "wall of shame", title: "Wall of Shame Leaderboard", channel: formatID(shame.Channel),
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
	kind     boardAction
	reaction dg.MessageReaction
	botUser  bool
}

type postKey struct {
	board   string
	message uint64
}

func (b *bot) threshold(board board, e *dg.Emoji) (int, bool) {
	emoji := e.MessageFormat()
	if slices.Contains(board.excluded, emoji) {
		return 0, false
	}
	if emoji == board.emoji {
		return board.threshold, true
	}
	if board.key != "onphone" {
		return 0, false
	}
	if e.ID == "" {
		return board.other, true
	}
	state := b.session.State
	state.RLock()
	defer state.RUnlock()
	for _, guild := range state.Guilds {
		for _, emoji := range guild.Emojis {
			if emoji.ID == e.ID && emoji.Available {
				if len(emoji.Roles) == 0 {
					return board.other, true
				}
				for _, m := range guild.Members {
					if state.User != nil && m.User != nil && m.User.ID == state.User.ID {
						return board.other, slices.ContainsFunc(m.Roles, func(id string) bool { return slices.Contains(emoji.Roles, id) })
					}
				}
			}
		}
	}
	return 0, false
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
	err := b.session.ChannelMessageDelete(formatID(post.Channel), formatID(post.ID))
	var rest *dg.RESTError
	if err != nil && !(errors.As(err, &rest) && rest.Response.StatusCode == http.StatusNotFound) {
		return err
	}
	delete(b.boardFallback, postKey{brd.key, message})
	if b.store != nil {
		return b.store.deletePost(brd.key, message)
	}
	return nil
}

func (b *bot) applyBoardEvent(brd board, event boardEvent) error {
	r := event.reaction
	msg := parseID(r.MessageID)
	if msg == 0 {
		return nil
	}
	primary := r.Emoji.MessageFormat() == brd.emoji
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
			user := parseID(r.UserID)
			report(b.store.removeReactions(brd.key, msg, &user))
		}
	case clearEmoji:
		if b.store != nil && primary {
			report(b.store.removeReactions(brd.key, msg, nil))
		}
	}
	if r.GuildID == "" || r.ChannelID == brd.channel {
		return nil
	}
	threshold, qualifies := b.threshold(brd, &r.Emoji)
	if !qualifies && (event.kind != addReaction || !primary) {
		return nil
	}
	post := b.post(brd, msg)
	if event.kind != addReaction && post == nil {
		return nil
	}
	if event.kind == addReaction {
		channel, err := b.lookupChannel(r.ChannelID)
		if err != nil {
			return err
		}
		if channel.IsThread() {
			channel, err = b.lookupChannel(channel.ParentID)
			if err != nil {
				return err
			}
		}
		if channel.NSFW {
			return nil
		}
	}
	source, err := b.session.ChannelMessage(r.ChannelID, r.MessageID)
	if err != nil {
		return err
	}
	source.GuildID = r.GuildID
	var author *uint64
	if !source.Author.Bot {
		id := parseID(source.Author.ID)
		author = &id
	}
	if event.kind == addReaction {
		reaction := findReaction(source, &r.Emoji)
		if reaction == nil {
			return nil
		}
		if b.store != nil && primary && !event.botUser && source.Author.ID != r.UserID {
			report(b.store.addReaction(brd.key, parseID(r.GuildID), msg, author, parseID(r.UserID)))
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
		_, err = b.session.ChannelMessageEdit(formatID(post.Channel), formatID(post.ID), title)
		return err
	}
	return b.createPost(brd, source, &r.Emoji, title, author)
}

func (b *bot) lookupChannel(id string) (*dg.Channel, error) {
	if channel, err := b.session.State.Channel(id); err == nil {
		return channel, nil
	}
	return b.session.Channel(id)
}

func findReaction(m *dg.Message, emoji *dg.Emoji) *dg.MessageReactions {
	for _, r := range m.Reactions {
		if r.Emoji.MessageFormat() == emoji.MessageFormat() {
			return r
		}
	}
	return nil
}

func (b *bot) boardTitle(brd board, m *dg.Message) string {
	var counts []string
	for _, reaction := range m.Reactions {
		if threshold, ok := b.threshold(brd, reaction.Emoji); ok && reaction.Count >= threshold {
			counts = append(counts, fmt.Sprintf("%s x **%d**", reaction.Emoji.MessageFormat(), reaction.Count))
		}
	}
	if len(counts) == 0 {
		return ""
	}
	return strings.Join(counts, " ") + " |<#" + m.ChannelID + ">"
}

func imageURL(m *dg.Message) string {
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

func (b *bot) createPost(brd board, source *dg.Message, emoji *dg.Emoji, title string, author *uint64) error {
	name, avatar := messageAuthor(source)
	main := &dg.MessageEmbed{Description: source.Content, Color: brd.color, Author: &dg.MessageEmbedAuthor{Name: name, IconURL: avatar}}
	if url := imageURL(source); url != "" {
		main.Image = &dg.MessageEmbedImage{URL: url}
	}
	embeds := []*dg.MessageEmbed{main}
	buttons := []dg.MessageComponent{dg.Button{Label: "Jump", Style: dg.LinkButton,
		URL: jump(source.GuildID, source.ChannelID, source.ID)}}
	if source.Type == dg.MessageTypeReply && source.MessageReference != nil {
		ref := source.MessageReference
		channel := firstNonempty(ref.ChannelID, source.ChannelID)
		buttons = append(buttons, dg.Button{Label: "Context", Style: dg.LinkButton,
			URL: jump(firstNonempty(ref.GuildID, source.GuildID), channel, ref.MessageID)})
		reply := source.ReferencedMessage
		if reply == nil && ref.MessageID != "" {
			var err error
			reply, err = b.session.ChannelMessage(channel, ref.MessageID)
			report(err)
		}
		if reply != nil {
			if url := imageURL(reply); url != "" {
				embeds = append(embeds, &dg.MessageEmbed{Title: "Reply to this message:", Description: reply.Content,
					Color: brd.color, Image: &dg.MessageEmbedImage{URL: url}})
			} else if reply.Content != "" {
				main.Fields = []*dg.MessageEmbedField{{Name: "Reply to the message:", Value: reply.Content}}
			}
		}
	}
	payload := &dg.MessageSend{Content: title, Embeds: embeds, Components: []dg.MessageComponent{dg.ActionsRow{Components: buttons}}}
	result, err := b.session.ChannelMessageSendComplex(brd.channel, payload)
	channel := brd.channel
	if err != nil {
		report(err)
		channel = source.ChannelID
		label := brd.label
		if brd.key == "ban" {
			label = "wall-of-shame"
		}
		payload.Embeds = append(embeds, &dg.MessageEmbed{
			Description: fmt.Sprintf("I would love to %s your message but I don't have access to that channel. Please %s my petition", label, brd.emoji),
			Color:       0xf1c40f, Image: &dg.MessageEmbedImage{URL: "https://media1.tenor.com/m/zdkG7NnnREoAAAAd/propaganda.gif"},
		})
		result, err = b.session.ChannelMessageSendComplex(channel, payload)
		if err != nil {
			return err
		}
	}
	msg := parseID(source.ID)
	post := boardPost{parseID(result.ID), parseID(channel), emoji.MessageFormat()}
	if b.store == nil {
		b.boardFallback[postKey{brd.key, msg}] = post
	} else if err := b.store.publish(brd.key, parseID(source.GuildID), msg, author, post); err != nil {
		report(err)
		b.boardFallback[postKey{brd.key, msg}] = post
	}
	return b.session.MessageReactionAdd(channel, result.ID, emoji.APIName())
}
