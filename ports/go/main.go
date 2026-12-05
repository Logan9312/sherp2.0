package main

import (
	"context"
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

	"github.com/disgoorg/disgo"
	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/bot/handlers"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/joho/godotenv"
)

type bot struct {
	client        *disgobot.Client
	data          *data
	cfg           config
	store         *store
	faq           *sheet
	http          *http.Client
	commands      map[string]func(*request) error
	syncMu        sync.Mutex
	boardQueueMu  sync.Mutex
	boardEvents   chan boardEvent
	boardFallback map[postKey]boardPost
	recent        recentMessages
	deletedMu     sync.Mutex
	snipeMu       sync.Mutex
	deleted       map[snowflake.ID][]deletedMessage
}

func newBot(cfg config, d *data, db *store, client *http.Client) *bot {
	b := &bot{data: d, cfg: cfg, store: db, http: client, boardEvents: make(chan boardEvent, 256),
		boardFallback: make(map[postKey]boardPost), deleted: make(map[snowflake.ID][]deletedMessage)}
	b.commands = b.sharedCommands()
	return b
}

// connect builds the Disgo client. Listeners run in gateway order, so the
// board handlers can queue events without extra synchronization.
func (b *bot) connect(token string) error {
	gatewayHandlers := handlers.GetGatewayHandlers()
	gatewayHandlers[gateway.EventTypeMessageDeleteBulk] = disgobot.NewGatewayEventHandler(gateway.EventTypeMessageDeleteBulk, b.messageDeleteBulk)
	client, err := disgo.New(token,
		disgobot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentsAll)),
		disgobot.WithRestClientConfigOpts(rest.WithHTTPClient(b.http)),
		disgobot.WithCacheConfigOpts(
			cache.WithCaches(cache.FlagGuilds, cache.FlagChannels, cache.FlagMembers, cache.FlagRoles, cache.FlagEmojis, cache.FlagMessages),
			cache.WithMessageCachePolicy(b.recent.admit),
		),
		disgobot.WithEventManagerConfigOpts(disgobot.WithGatewayHandlers(gatewayHandlers)),
		disgobot.WithEventListeners(b.router()),
		disgobot.WithEventListenerFunc(b.ready),
		disgobot.WithEventListenerFunc(b.message),
		disgobot.WithEventListenerFunc(b.reactionAdd),
		disgobot.WithEventListenerFunc(b.reactionRemove),
		disgobot.WithEventListenerFunc(b.reactionRemoveAll),
		disgobot.WithEventListenerFunc(b.reactionRemoveEmoji),
		disgobot.WithEventListenerFunc(b.messageDelete),
	)
	if err != nil {
		return err
	}
	b.client = client
	b.recent.caches = client.Caches
	return nil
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
	b := newBot(cfg, d, db, client)
	if cfg.FAQ.URL != "" {
		b.faq, err = openSheet(cfg.FAQ.URL, client)
		if err != nil {
			slog.Error("open FAQ sheet", "error", err)
		}
	}
	if err := b.connect(token); err != nil {
		return err
	}
	if id := snowflake.GetEnv("DISCORD_APP_ID"); id != 0 {
		b.client.ApplicationID = id
	}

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
	err = b.client.OpenGateway(ctx)
	if err == nil {
		<-ctx.Done()
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		b.client.Close(closeCtx)
		cancel()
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

func (b *bot) ready(*events.Ready) {
	go func() {
		b.syncMu.Lock()
		defer b.syncMu.Unlock()
		for _, guild := range b.cfg.General.GuildIDs {
			count, err := b.sync(snowflake.ID(guild))
			if err != nil {
				slog.Error("sync slash commands", "guild", guild, "error", err)
			} else {
				slog.Info("synced slash commands", "guild", guild, "count", count)
			}
		}
	}()
}

// sync publishes the guild commands to a configured guild, or the global
// commands when guild is zero.
func (b *bot) sync(guild snowflake.ID) (int, error) {
	commands := b.data.registration.Guild
	if guild == 0 {
		commands = b.data.registration.Global
		if len(b.cfg.General.GuildIDs) == 0 {
			commands = slices.Concat(commands, b.data.registration.Guild)
		}
	} else if !slices.Contains(b.cfg.General.GuildIDs, uint64(guild)) {
		commands = nil
	}
	creates := make([]discord.ApplicationCommandCreate, 0, len(commands))
	for _, command := range commands {
		if command.Name == "faq" && b.faq == nil || b.store == nil && isLeaderboard(command.Name) {
			continue
		}
		creates = append(creates, command.SlashCommandCreate)
	}
	var result []discord.ApplicationCommand
	var err error
	if guild == 0 {
		result, err = b.client.Rest.SetGlobalCommands(b.client.ApplicationID, creates)
	} else {
		result, err = b.client.Rest.SetGuildCommands(b.client.ApplicationID, guild, creates)
	}
	return len(result), err
}

func (b *bot) message(event *events.MessageCreate) {
	m := event.Message
	if m.Author.Bot {
		return
	}
	go func() {
		r := request{bot: b, message: m}
		if m.GuildID == nil && m.Author.ID == sherpID {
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
			if name == "help" {
				report(b.help(&r))
			} else if command, ok := b.commands[name]; ok {
				report(command(&r))
			}
		}
	}()
}

func report(err error) {
	if err == nil {
		return
	}
	var restErr *rest.Error
	if errors.As(err, &restErr) && restErr.Response != nil {
		slog.Error("Discord request failed", "status", restErr.Response.StatusCode, "code", restErr.Code)
		return
	}
	slog.Error("bot operation failed", "error", err)
}

func restStatus(err error) int {
	var restErr *rest.Error
	if errors.As(err, &restErr) && restErr.Response != nil {
		return restErr.Response.StatusCode
	}
	return 0
}

func formatID(id uint64) string {
	return strconv.FormatUint(id, 10)
}

func jump(guild, channel, message snowflake.ID) string {
	where := "@me"
	if guild != 0 {
		where = guild.String()
	}
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", where, channel, message)
}

func idOrZero(id *snowflake.ID) snowflake.ID {
	if id == nil {
		return 0
	}
	return *id
}
