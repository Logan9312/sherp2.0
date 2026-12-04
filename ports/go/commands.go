package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	dg "github.com/bwmarrin/discordgo"
)

const (
	sherpID           = "212613981465083906"
	sherpReplyChannel = "1183281507842924645"
	sherpFooter       = "Another task completed by the Sherpmail distribution system."
	mailError         = "❌ An unexpected error has occurred!"
)

type request struct {
	bot         *bot
	message     *dg.Message
	interaction *dg.Interaction
	responded   bool
}

func (r *request) guild() string {
	if r.interaction != nil {
		return r.interaction.GuildID
	}
	return r.message.GuildID
}

func (r *request) channel() string {
	if r.interaction != nil {
		return r.interaction.ChannelID
	}
	return r.message.ChannelID
}

func (r *request) user() *dg.User {
	if r.interaction != nil {
		if r.interaction.Member != nil {
			return r.interaction.Member.User
		}
		return r.interaction.User
	}
	return r.message.Author
}

func (r *request) deferReply() error {
	err := r.bot.session.InteractionRespond(r.interaction, &dg.InteractionResponse{
		Type: dg.InteractionResponseDeferredChannelMessageWithSource,
	})
	r.responded = err == nil
	return err
}

func (r *request) send(content string, embeds []*dg.MessageEmbed, files []*dg.File, private bool) error {
	s := r.bot.session
	if r.interaction == nil {
		_, err := s.ChannelMessageSendComplex(r.channel(), &dg.MessageSend{Content: content, Embeds: embeds, Files: files})
		return err
	}
	var flags dg.MessageFlags
	if private {
		flags = dg.MessageFlagsEphemeral
	}
	if r.responded {
		_, err := s.FollowupMessageCreate(r.interaction, true, &dg.WebhookParams{Content: content, Embeds: embeds, Files: files, Flags: flags})
		return err
	}
	err := s.InteractionRespond(r.interaction, &dg.InteractionResponse{
		Type: dg.InteractionResponseChannelMessageWithSource,
		Data: &dg.InteractionResponseData{Content: content, Embeds: embeds, Files: files, Flags: flags},
	})
	r.responded = err == nil
	return err
}

func (r *request) text(content string) error {
	return r.send(content, nil, nil, false)
}

func (r *request) embed(embed *dg.MessageEmbed) error {
	return r.send("", []*dg.MessageEmbed{embed}, nil, false)
}

func (b *bot) command(r *request, name, action string, options []*dg.ApplicationCommandInteractionDataOption) error {
	d := b.data
	if p, ok := d.photos[name]; ok {
		embed := &dg.MessageEmbed{Title: p.Title, Description: p.Description, Color: 3447003, Image: &dg.MessageEmbedImage{URL: p.Image}}
		var files []*dg.File
		if p.File != "" {
			file, err := os.Open(filepath.Join("attachments", p.File))
			if err != nil {
				return err
			}
			defer file.Close()
			files = []*dg.File{{Name: p.File, Reader: file}}
		}
		return r.send("", []*dg.MessageEmbed{embed}, files, false)
	}
	switch name {
	case "8ball":
		return r.text(choose(d.ball.Options))
	case "sync":
		if r.interaction != nil {
			if err := r.deferReply(); err != nil {
				return err
			}
		}
		b.syncMu.Lock()
		count, err := b.sync(r.guild())
		b.syncMu.Unlock()
		if err != nil {
			return err
		}
		return r.text(fmt.Sprintf("Synced %d commands", count))
	case "snipe":
		return b.snipe(r)
	case "leaderboard", "wosleaderboard", "position", "wosposition":
		return b.leaderboard(r, name)
	case "help":
		if r.message != nil {
			args := strings.Fields(strings.TrimPrefix(r.message.Content, "?help"))
			if len(args) > 0 {
				return r.text(b.commandHelp(args))
			}
		}
	}
	if r.interaction == nil {
		return nil
	}
	switch name {
	case "pasta":
		return r.text(choose(d.pastas))
	case "course":
		return r.text(d.courseReply(action, textOption(options, "department"), textOption(options, "course")))
	case "kattis":
		switch action {
		case "book":
			return r.text(d.book.Book)
		case "problem":
			difficulty, _ := getOption(options, "difficulty").(float64)
			return r.text(d.problemReply(int(difficulty)))
		case "by-category":
			return r.text(d.categoryReply(textOption(options, "category")))
		case "rank":
			return r.text("https://open.kattis.com/ranklist")
		case "contests":
			return r.text("https://open.kattis.com/problem-sources/")
		}
	case "ship":
		return b.ship(r, options)
	case "sherpmail":
		return b.sendSherpmail(r, textOption(options, "msg"))
	case "faq":
		return b.faqCommand(r, action, options)
	}
	return nil
}

var helpMentions = strings.NewReplacer("@everyone", "@\u200beveryone", "@here", "@\u200bhere", "<@", "<@\u200b")

func (b *bot) commandHelp(args []string) string {
	name := args[0]
	description, help := "", ""
	if name == "help" {
		help = "Shows this message\n\nArguments:\n  command No description given"
	} else if isLeaderboard(name) && b.store != nil {
		for _, command := range b.data.registration.Guild {
			if command.Name == name {
				help = command.Description + "\n"
				break
			}
		}
	} else {
		for _, command := range b.data.registration.Global {
			if command.Name == name {
				description = command.Description + "\n\n"
				break
			}
		}
	}
	if description == "" && help == "" {
		return fmt.Sprintf("No command called \"%s\" found.", helpMentions.Replace(name))
	}
	if len(args) > 1 {
		return fmt.Sprintf("Command \"%s\" has no subcommands.", name)
	}
	if help != "" {
		help += "\n"
	}
	return "```\n" + description + "?" + name + "\n\n" + help + "```"
}

func (b *bot) ship(r *request, options []*dg.ApplicationCommandInteractionDataOption) error {
	resolved := r.interaction.ApplicationCommandData().Resolved
	first, second := textOption(options, "first_user"), textOption(options, "second_user")
	if first == second {
		return r.send("No narcissism allowed.", nil, nil, true)
	}
	if resolved == nil || resolved.Users[first] == nil || resolved.Users[second] == nil {
		return fmt.Errorf("missing ship users")
	}
	compat := (parseID(first)%101 + parseID(second)%101) % 101
	name := func(id string) string {
		if member := resolved.Members[id]; member != nil && member.Nick != "" {
			return member.Nick
		}
		return resolved.Users[id].DisplayName()
	}
	slogan := b.data.shipSlogan(compat)
	return r.embed(&dg.MessageEmbed{
		Title:       fmt.Sprintf("%s and %s are %d%% compatible!", name(first), name(second), compat),
		Description: slogan.Message, Thumbnail: &dg.MessageEmbedThumbnail{URL: slogan.Image},
	})
}

func mailEmbed(title, message, footer string, color int) *dg.MessageEmbed {
	return &dg.MessageEmbed{Title: title, Description: message, Color: color, Footer: &dg.MessageEmbedFooter{Text: footer}}
}

func (b *bot) sendSherpmail(r *request, message string) error {
	if err := r.deferReply(); err != nil {
		return err
	}
	user := r.user()
	footer := "From: " + user.String() + " | UID: " + user.ID
	incoming := mailEmbed(fmt.Sprintf("📬 You've got mail! **@%s** sent you the following:", user.Username), message, footer, 0xf1c40f)
	dm, err := b.session.UserChannelCreate(sherpID)
	if err == nil {
		_, err = b.session.ChannelMessageSendEmbed(dm.ID, incoming)
	}
	if err != nil {
		report(err)
		return r.text(mailError)
	}
	return r.embed(mailEmbed("📫 Outgoing! The following message has been mailed to Sherp:", message, footer, 0x2ecc71))
}

func (b *bot) forwardSherpReply(r *request) {
	m := r.message
	incoming := mailEmbed("📬 You've got mail! This is what Sherp said:", m.Content, sherpFooter, 0xf1c40f)
	_, err := b.session.ChannelMessageSendEmbed(sherpReplyChannel, incoming)
	response := &dg.MessageSend{Reference: m.Reference(), AllowedMentions: &dg.MessageAllowedMentions{}}
	if err == nil {
		response.Embeds = []*dg.MessageEmbed{mailEmbed("📫 Outgoing! The following reply was sent:", m.Content, sherpFooter, 0x2ecc71)}
	} else {
		report(err)
		response.Content = mailError
	}
	_, err = b.session.ChannelMessageSendComplex(m.ChannelID, response)
	report(err)
}
