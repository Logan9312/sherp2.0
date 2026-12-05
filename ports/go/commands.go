package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/handler/middleware"
	"github.com/disgoorg/snowflake/v2"
)

const (
	sherpID           = snowflake.ID(212613981465083906)
	sherpReplyChannel = snowflake.ID(1183281507842924645)
	sherpFooter       = "Another task completed by the Sherpmail distribution system."
	mailError         = "❌ An unexpected error has occurred!"
)

// request is a prefix command message or a slash command interaction.
type request struct {
	bot       *bot
	event     *handler.CommandEvent
	message   discord.Message
	responded bool
}

func (r *request) guild() snowflake.ID {
	if r.event != nil {
		return idOrZero(r.event.GuildID())
	}
	return idOrZero(r.message.GuildID)
}

func (r *request) channel() snowflake.ID {
	if r.event != nil {
		return r.event.Channel().ID()
	}
	return r.message.ChannelID
}

func (r *request) user() discord.User {
	if r.event != nil {
		return r.event.User()
	}
	return r.message.Author
}

func (r *request) options() discord.SlashCommandInteractionData {
	return r.event.SlashCommandInteractionData()
}

func (r *request) action() string {
	return r.event.Vars["action"]
}

func (r *request) deferReply() error {
	if r.event == nil {
		return nil
	}
	err := r.event.DeferCreateMessage(false)
	r.responded = err == nil
	return err
}

func (r *request) send(message discord.MessageCreate, private bool) error {
	if r.event == nil {
		_, err := r.bot.client.Rest.CreateMessage(r.channel(), message)
		return err
	}
	if private {
		message.Flags = discord.MessageFlagEphemeral
	}
	if r.responded {
		_, err := r.event.CreateFollowupMessage(message)
		return err
	}
	err := r.event.CreateMessage(message)
	r.responded = err == nil
	return err
}

func (r *request) text(content string) error {
	return r.send(discord.MessageCreate{Content: content}, false)
}

func (r *request) embed(embed discord.Embed) error {
	return r.send(discord.MessageCreate{Embeds: []discord.Embed{embed}}, false)
}

// sharedCommands run from both ?prefix messages and slash commands.
func (b *bot) sharedCommands() map[string]func(*request) error {
	commands := map[string]func(*request) error{
		"8ball": func(r *request) error { return r.text(choose(b.data.ball.Options)) },
		"sync":  b.syncCommand,
		"snipe": b.snipe,
	}
	for name := range b.data.photos {
		commands[name] = func(r *request) error { return b.photo(r, name) }
	}
	for _, name := range []string{"leaderboard", "wosleaderboard", "position", "wosposition"} {
		commands[name] = func(r *request) error { return b.leaderboard(r, name) }
	}
	return commands
}

func (b *bot) router() *handler.Mux {
	mux := handler.New()
	mux.Use(middleware.GoErr(func(_ *handler.InteractionEvent, err error) { report(err) }))
	// Static replies take precedence, as they do in the Python bot.
	for name, reply := range b.data.commands {
		if name, ok := strings.CutPrefix(name, "?"); ok {
			mux.SlashCommand("/"+name, b.slash(func(r *request) error { return r.text(reply) }))
		}
	}
	for name, command := range b.commands {
		mux.SlashCommand("/"+name, b.slash(command))
	}
	mux.SlashCommand("/pasta", b.slash(func(r *request) error { return r.text(choose(b.data.pastas)) }))
	mux.SlashCommand("/course/{action}", b.slash(func(r *request) error {
		data := r.options()
		return r.text(b.data.courseReply(r.action(), data.String("department"), data.String("course")))
	}))
	mux.SlashCommand("/kattis/{action}", b.slash(b.kattis))
	mux.SlashCommand("/ship", b.slash(b.ship))
	mux.SlashCommand("/sherpmail", b.slash(b.sendSherpmail))
	mux.SlashCommand("/faq/{action}", b.slash(b.faqCommand))
	return mux
}

func (b *bot) slash(command func(*request) error) handler.SlashCommandHandler {
	return func(_ discord.SlashCommandInteractionData, event *handler.CommandEvent) error {
		return command(&request{bot: b, event: event})
	}
}

func (b *bot) photo(r *request, name string) error {
	p := b.data.photos[name]
	message := discord.MessageCreate{Embeds: []discord.Embed{{
		Title: p.Title, Description: p.Description, Color: 3447003, Image: &discord.EmbedResource{URL: p.Image},
	}}}
	if p.File != "" {
		file, err := os.Open(filepath.Join("attachments", p.File))
		if err != nil {
			return err
		}
		defer file.Close()
		message.Files = []*discord.File{{Name: p.File, Reader: file}}
	}
	return r.send(message, false)
}

func (b *bot) syncCommand(r *request) error {
	if err := r.deferReply(); err != nil {
		return err
	}
	b.syncMu.Lock()
	count, err := b.sync(r.guild())
	b.syncMu.Unlock()
	if err != nil {
		return err
	}
	return r.text(fmt.Sprintf("Synced %d commands", count))
}

func (b *bot) kattis(r *request) error {
	d := b.data
	switch r.action() {
	case "book":
		return r.text(d.book.Book)
	case "problem":
		return r.text(d.problemReply(r.options().Int("difficulty")))
	case "by-category":
		return r.text(d.categoryReply(r.options().String("category")))
	case "rank":
		return r.text("https://open.kattis.com/ranklist")
	case "contests":
		return r.text("https://open.kattis.com/problem-sources/")
	}
	return nil
}

var helpMentions = strings.NewReplacer("@everyone", "@​everyone", "@here", "@​here", "<@", "<@​")

func (b *bot) help(r *request) error {
	args := strings.Fields(strings.TrimPrefix(r.message.Content, "?help"))
	if len(args) == 0 {
		return nil
	}
	return r.text(b.commandHelp(args))
}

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

func (b *bot) ship(r *request) error {
	data := r.options()
	first, second := data.User("first_user"), data.User("second_user")
	if first.ID == second.ID {
		return r.send(discord.MessageCreate{Content: "No narcissism allowed."}, true)
	}
	compat := (uint64(first.ID)%101 + uint64(second.ID)%101) % 101
	name := func(option string, user discord.User) string {
		if member, ok := data.OptMember(option); ok && member.Nick != nil && *member.Nick != "" {
			return *member.Nick
		}
		return user.EffectiveName()
	}
	slogan := b.data.shipSlogan(compat)
	return r.embed(discord.Embed{
		Title:       fmt.Sprintf("%s and %s are %d%% compatible!", name("first_user", first), name("second_user", second), compat),
		Description: slogan.Message, Thumbnail: &discord.EmbedResource{URL: slogan.Image},
	})
}

func mailEmbed(title, message, footer string, color int) discord.Embed {
	return discord.Embed{Title: title, Description: message, Color: color, Footer: &discord.EmbedFooter{Text: footer}}
}

func (b *bot) sendSherpmail(r *request) error {
	if err := r.deferReply(); err != nil {
		return err
	}
	message := r.options().String("msg")
	user := r.user()
	footer := "From: " + user.Tag() + " | UID: " + user.ID.String()
	incoming := mailEmbed(fmt.Sprintf("📬 You've got mail! **@%s** sent you the following:", user.Username), message, footer, 0xf1c40f)
	if err := b.sendDM(sherpID, incoming); err != nil {
		report(err)
		return r.text(mailError)
	}
	return r.embed(mailEmbed("📫 Outgoing! The following message has been mailed to Sherp:", message, footer, 0x2ecc71))
}

func (b *bot) sendDM(user snowflake.ID, embed discord.Embed) error {
	dm, err := b.client.Rest.CreateDMChannel(user)
	if err == nil {
		_, err = b.client.Rest.CreateMessage(dm.ID(), discord.MessageCreate{Embeds: []discord.Embed{embed}})
	}
	return err
}

func (b *bot) forwardSherpReply(r *request) {
	m := r.message
	rest := b.client.Rest
	incoming := mailEmbed("📬 You've got mail! This is what Sherp said:", m.Content, sherpFooter, 0xf1c40f)
	_, err := rest.CreateMessage(sherpReplyChannel, discord.MessageCreate{Embeds: []discord.Embed{incoming}})
	response := discord.MessageCreate{
		MessageReference: &discord.MessageReference{MessageID: &m.ID, ChannelID: &m.ChannelID},
		AllowedMentions:  &discord.AllowedMentions{},
	}
	if err == nil {
		response.Embeds = []discord.Embed{mailEmbed("📫 Outgoing! The following reply was sent:", m.Content, sherpFooter, 0x2ecc71)}
	} else {
		report(err)
		response.Content = mailError
	}
	_, err = rest.CreateMessage(m.ChannelID, response)
	report(err)
}
