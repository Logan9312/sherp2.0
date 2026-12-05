package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Logan9312/sherp2.0/ports/shared"
	"github.com/disgoorg/disgo/discord"
	"github.com/pelletier/go-toml/v2"
)

type boardConfig struct {
	Channel          uint64
	Emoji            string
	OnPhoneEmoji     string   `toml:"onphone_emoji"`
	BanEmoji         string   `toml:"ban_emoji"`
	OnPhoneThreshold int      `toml:"onphone_threshold"`
	BanThreshold     int      `toml:"ban_threshold"`
	OtherThreshold   int      `toml:"other_threshold"`
	Excluded         []string `toml:"excluded_emojis"`
}

type config struct {
	General struct {
		GuildIDs []uint64 `toml:"guild_ids"`
	}
	Snipe  struct{ Timer float64 }
	Boards struct {
		DBPath string `toml:"db_path"`
	}
	FAQ struct {
		URL       string `toml:"gsheet_url"`
		AdminRole string `toml:"admin_role_name"`
	}
	Starboard   boardConfig
	WallOfShame boardConfig `toml:"wallofshame"`
}

func loadConfig() (config, error) {
	var cfg config
	cfg.General.GuildIDs = []uint64{402891511991369740}
	cfg.Snipe.Timer = 10
	cfg.Boards.DBPath = "db/boards.db"
	cfg.Starboard = boardConfig{Channel: 1133260871049691257, Emoji: "<:OnPhone:1062142401973588039>", OnPhoneThreshold: 3, OtherThreshold: 5, Excluded: []string{"<:ban:939740396286791741>"}}
	cfg.WallOfShame = boardConfig{Channel: 1519463378903629824, Emoji: "<:ban:939740396286791741>", BanThreshold: 3}
	content, err := os.ReadFile("bot_config.toml")
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	return cfg, toml.Unmarshal(content, &cfg)
}

type course struct {
	Name, Faculty string
	Desc, Raw     *string
}

type photo struct{ Title, Description, Image, File string }
type slogan struct{ Message, Image string }
type registration struct{ Guild, Global []slashCommand }

// slashCommand decodes a shared manifest entry into Disgo's command builder.
type slashCommand struct{ discord.SlashCommandCreate }

func (c *slashCommand) UnmarshalJSON(input []byte) error {
	type plain discord.SlashCommandCreate
	var raw struct {
		plain
		Options []discord.UnmarshalApplicationCommandOption `json:"options"`
	}
	if err := json.Unmarshal(input, &raw); err != nil {
		return err
	}
	c.SlashCommandCreate = discord.SlashCommandCreate(raw.plain)
	c.Options = nil
	for _, option := range raw.Options {
		c.Options = append(c.Options, option.ApplicationCommandOption)
	}
	return nil
}

type data struct {
	commands     map[string]string
	pastas       []string
	ball         struct{ Options []string }
	catalog      struct{ Courses map[string]map[string]course }
	book         struct{ Book string }
	problems     map[string][]string
	categories   ordered[[]string]
	slogans      ordered[slogan]
	photos       map[string]photo
	registration registration
}

type orderedEntry[T any] struct {
	key   string
	value T
}

type ordered[T any] []orderedEntry[T]

func (entries *ordered[T]) UnmarshalJSON(input []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(input))
	start, err := decoder.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('{') {
		return fmt.Errorf("expected a JSON object")
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		var value T
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		*entries = append(*entries, orderedEntry[T]{token.(string), value})
	}
	_, err = decoder.Token()
	return err
}

func loadJSON(files fs.FS, name string, target any) error {
	content, err := fs.ReadFile(files, name)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(content, target); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func loadData() (*data, error) {
	d := &data{}
	files := os.DirFS("data")
	for _, file := range []struct {
		name   string
		target any
	}{
		{"commands.json", &d.commands}, {"copypasta.json", &d.pastas},
		{"8ball.json", &d.ball}, {"ualberta.ca.json", &d.catalog},
		{"kattis.json", &d.book}, {"problems.json", &d.problems},
		{"specific.json", &d.categories}, {"ship-thresholds.json", &d.slogans},
	} {
		if err := loadJSON(files, file.name, file.target); err != nil {
			return nil, err
		}
	}
	if err := loadJSON(shared.Files, "photos.json", &d.photos); err != nil {
		return nil, err
	}
	if err := loadJSON(shared.Files, "commands.json", &d.registration); err != nil {
		return nil, err
	}
	cmds := make([]string, 0, len(d.commands))
	for key := range d.commands {
		if name, ok := strings.CutPrefix(key, "?"); ok {
			cmds = append(cmds, name)
		}
	}
	slices.Sort(cmds)
	for _, name := range cmds {
		d.registration.Guild = append(d.registration.Guild, slashCommand{discord.SlashCommandCreate{
			Name: name, Description: "Run the " + name + " command.",
		}})
	}
	d.problems["any"] = slices.Concat(d.problems["easy"], d.problems["medium"], d.problems["hard"])
	return d, nil
}

func strip(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r >= '\x1c' && r <= '\x1f' })
}

func (d *data) staticReply(input string) string {
	input = strip(input)
	if !strings.HasPrefix(input, "?") || strings.Contains(input, " ") {
		return ""
	}
	// Python lowercases this character to two code points.
	input = strings.ReplaceAll(input, "İ", "i\u0307")
	return d.commands[strings.ToLower(input)]
}

func (d *data) courseReply(action, dept, code string) string {
	dept, code = strings.ToUpper(strip(dept)), strings.ToUpper(strip(code))
	courses, ok := d.catalog.Courses[dept]
	if !ok {
		return "Could not find **" + dept + "**"
	}
	c, ok := courses[code]
	if !ok {
		return "Could not find **" + code + "** in the " + dept + " department"
	}
	heading := "**" + dept + " " + code + " - " + c.Name + "**\n"
	if action == "prereq" {
		if c.Raw == nil {
			return heading + "No prerequisites"
		}
		return heading + *c.Raw
	}
	if c.Desc == nil {
		return "There is no available course description for **" + dept + " " + code + "**."
	}
	return heading + c.Faculty + "\n" + *c.Desc
}

func choose(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[rand.IntN(len(values))]
}

func (d *data) problemReply(level int) string {
	levels := [...]string{"easy", "medium", "hard", "any"}
	if level < 0 || level >= len(levels) {
		return "Invalid problem difficulty"
	}
	return "https://open.kattis.com/problems/" + choose(d.problems[levels[level]])
}

func (d *data) categoryReply(name string) string {
	var available strings.Builder
	available.WriteString("No problem from this category found!\nTry one of these categories instead:\n")
	for _, category := range d.categories {
		if category.key == name {
			return "https://open.kattis.com/problems/" + choose(category.value)
		}
		available.WriteString(category.key + "\n")
	}
	return available.String()
}

func (d *data) shipSlogan(compat uint64) slogan {
	for _, entry := range d.slogans {
		threshold, err := strconv.ParseUint(entry.key, 10, 64)
		if err == nil && compat >= threshold {
			return entry.value
		}
	}
	return slogan{}
}
