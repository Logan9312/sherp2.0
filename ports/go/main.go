package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	dg "github.com/bwmarrin/discordgo"
	"github.com/joho/godotenv"
)

type bot struct {
	session       *dg.Session
	data          *data
	cfg           config
	store         *store
	faq           *sheet
	client        *http.Client
	appID         string
	syncMu        sync.Mutex
	boardQueueMu  sync.Mutex
	boardEvents   chan boardEvent
	boardFallback map[postKey]boardPost
	recent        [][2]string
	deletedMu     sync.Mutex
	snipeMu       sync.Mutex
	deleted       map[string][]deletedMessage
}

func run() error {
	_ = godotenv.Load()
	if len(os.Args) > 1 && os.Args[1] == "--bench" {
		return benchmark(os.Args[2:])
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	d, err := loadData()
	if err != nil {
		return err
	}
	token := os.Getenv("BOT_TOKEN")
	if token == "" {
		return errors.New("BOT_TOKEN must be set")
	}
	db, err := openStore(cfg.Boards.DBPath)
	if err != nil {
		slog.Error("open board database", "error", err)
	} else {
		defer db.db.Close()
	}
	client := &http.Client{Timeout: 15 * time.Second}
	b := &bot{data: d, cfg: cfg, store: db, client: client,
		boardEvents: make(chan boardEvent, 256), boardFallback: make(map[postKey]boardPost), deleted: make(map[string][]deletedMessage)}
	if cfg.FAQ.URL != "" {
		b.faq, err = openSheet(cfg.FAQ.URL, client)
		if err != nil {
			slog.Error("open FAQ sheet", "error", err)
		}
	}

	s, err := dg.New("Bot " + token)
	if err != nil {
		return err
	}
	b.session = s
	s.Client = client
	s.Identify.Intents = dg.IntentsAll
	s.State.MaxMessageCount = 1000
	// Queue board events on the gateway thread to preserve their arrival order.
	s.SyncEvents = true
	s.AddHandler(b.ready)
	s.AddHandler(b.message)
	s.AddHandler(b.interaction)
	s.AddHandler(b.gatewayBoardEvent)
	s.AddHandler(func(_ *dg.Session, event *dg.MessageDelete) {
		b.forgetRecent(event.ID)
		if event.BeforeDelete != nil {
			go b.captureDeleted(event.BeforeDelete)
		}
	})

	s.AddHandler(func(_ *dg.Session, event *dg.MessageDeleteBulk) {
		for _, id := range event.Messages {
			b.forgetRecent(id)
		}
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan struct{})
	queued := b.boardEvents
	go func() {
		defer close(done)
		for event := range queued {
			b.handleBoardEvent(event)
		}
	}()
	err = s.Open()
	if err == nil {
		<-ctx.Done()
		err = s.Close()
	}
	b.boardQueueMu.Lock()
	close(b.boardEvents)
	b.boardEvents = nil
	b.boardQueueMu.Unlock()
	<-done
	return err
}

func main() {
	if err := run(); err != nil {
		slog.Error("sherp", "error", err)
		os.Exit(1)
	}
}

func (b *bot) ready(_ *dg.Session, event *dg.Ready) {
	id := os.Getenv("DISCORD_APP_ID")
	if id == "" && event.Application != nil {
		id = event.Application.ID
	}
	if id == "" {
		id = event.User.ID
	}
	go func() {
		b.syncMu.Lock()
		defer b.syncMu.Unlock()
		b.appID = id
		for _, guild := range b.cfg.General.GuildIDs {
			key := strconv.FormatUint(guild, 10)
			count, err := b.sync(key)
			if err != nil {
				slog.Error("sync slash commands", "guild", key, "error", err)
			} else {
				slog.Info("synced slash commands", "guild", key, "count", count)
			}
		}
	}()
}

func (b *bot) sync(guild string) (int, error) {
	commands := b.data.registration.Guild
	if guild == "" {
		commands = b.data.registration.Global
		if len(b.cfg.General.GuildIDs) == 0 {
			commands = slices.Concat(commands, b.data.registration.Guild)
		}
	} else if !containsGuild(b.cfg.General.GuildIDs, guild) {
		commands = []*dg.ApplicationCommand{}
	}
	filtered := make([]*dg.ApplicationCommand, 0, len(commands))
	for _, command := range commands {
		if command.Name == "faq" && b.faq == nil {
			continue
		}
		if b.store == nil && isLeaderboard(command.Name) {
			continue
		}
		filtered = append(filtered, command)
	}
	result, err := b.session.ApplicationCommandBulkOverwrite(b.appID, guild, filtered)
	return len(result), err
}

func containsGuild(ids []uint64, guild string) bool {
	for _, id := range ids {
		if strconv.FormatUint(id, 10) == guild {
			return true
		}
	}
	return false
}

func (b *bot) message(_ *dg.Session, event *dg.MessageCreate) {
	m := *event.Message
	b.remember(&m)
	if m.Author == nil || m.Author.Bot {
		return
	}
	go func() {
		r := request{bot: b, message: &m}
		if m.GuildID == "" && m.Author.ID == sherpID {
			b.forwardSherpReply(&r)
		}
		if reply := b.data.staticReply(m.Content); reply != "" {
			report(r.text(reply))
			return
		}
		if strings.Contains(m.Content, "?pasta") {
			report(r.text(choose(b.data.pastas)))
		}
		if body, ok := strings.CutPrefix(m.Content, "?"); ok {
			name := body
			for index, ch := range body {
				if strip(string(ch)) == "" {
					name = body[:index]
					break
				}
			}
			report(b.command(&r, name, "", nil))
		}
	}()
}

func (b *bot) interaction(_ *dg.Session, event *dg.InteractionCreate) {
	if event.Type != dg.InteractionApplicationCommand {
		return
	}
	command := event.ApplicationCommandData()
	name, action, options := command.Name, "", command.Options
	if len(options) > 0 && options[0].Type == dg.ApplicationCommandOptionSubCommand {
		action, options = options[0].Name, options[0].Options
	}
	go func() {
		r := request{bot: b, interaction: event.Interaction}
		if reply, ok := b.data.commands["?"+name]; ok {
			report(r.text(reply))
			return
		}
		report(b.command(&r, name, action, options))
	}()
}

func report(err error) {
	if err == nil {
		return
	}
	var rest *dg.RESTError
	if errors.As(err, &rest) && rest.Response != nil {
		code := 0
		if rest.Message != nil {
			code = rest.Message.Code
		}
		slog.Error("Discord request failed", "status", rest.Response.StatusCode, "code", code)
		return
	}
	slog.Error("bot operation failed", "error", err)
}

func getOption(options []*dg.ApplicationCommandInteractionDataOption, name string) any {
	for _, opt := range options {
		if opt.Name == name {
			return opt.Value
		}
	}
	return nil
}

func textOption(options []*dg.ApplicationCommandInteractionDataOption, name string) string {
	text, _ := getOption(options, name).(string)
	return text
}

// discordgo does not expose the remove-one-emoji event as a typed event.
func (b *bot) gatewayBoardEvent(_ *dg.Session, event *dg.Event) {
	switch event.Type {
	case "MESSAGE_REACTION_ADD":
		data := event.Struct.(*dg.MessageReactionAdd)
		if data.Member != nil && data.Member.User != nil {
			b.enqueueBoardEvent(boardEvent{kind: addReaction, reaction: *data.MessageReaction, botUser: data.Member.User.Bot})
		}
	case "MESSAGE_REACTION_REMOVE":
		data := event.Struct.(*dg.MessageReactionRemove)
		b.enqueueBoardEvent(boardEvent{kind: removeReaction, reaction: *data.MessageReaction})
	case "MESSAGE_REACTION_REMOVE_ALL":
		data := event.Struct.(*dg.MessageReactionRemoveAll)
		b.enqueueBoardEvent(boardEvent{kind: clearReactions, reaction: *data.MessageReaction})
	case "MESSAGE_REACTION_REMOVE_EMOJI":
		var reaction dg.MessageReaction
		if err := json.Unmarshal(event.RawData, &reaction); err != nil {
			report(err)
			return
		}
		b.enqueueBoardEvent(boardEvent{kind: clearEmoji, reaction: reaction})
	case "MESSAGE_DELETE":
		data := event.Struct.(*dg.MessageDelete)
		b.enqueueBoardEvent(boardEvent{kind: deleteMessage, reaction: dg.MessageReaction{MessageID: data.ID}})
	case "MESSAGE_DELETE_BULK":
		data := event.Struct.(*dg.MessageDeleteBulk)
		for _, id := range data.Messages {
			b.enqueueBoardEvent(boardEvent{kind: deleteMessage, reaction: dg.MessageReaction{MessageID: id}})
		}
	}
}

func (b *bot) enqueueBoardEvent(event boardEvent) {
	b.boardQueueMu.Lock()
	defer b.boardQueueMu.Unlock()
	if b.boardEvents != nil {
		b.boardEvents <- event
	}
}

func parseID(id string) uint64 {
	n, _ := strconv.ParseUint(id, 10, 64)
	return n
}

func formatID(id uint64) string {
	return strconv.FormatUint(id, 10)
}

func jump(guild, channel, message string) string {
	if guild == "" {
		guild = "@me"
	}
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", guild, channel, message)
}
