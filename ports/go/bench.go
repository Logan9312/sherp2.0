package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/mattn/go-sqlite3"
)

type workload struct {
	Static []string
	Course [][3]string
	Board  []boardStep
}

type boardStep struct {
	Action    string
	Message   uint64
	User      uint64
	BotAuthor bool `json:"bot_author"`
}

func benchmark(args []string) error {
	if len(args) != 3 {
		return fmt.Errorf("usage: --bench CASE ITERATIONS DB_PATH")
	}
	mode, path := args[0], args[2]
	iterations, err := strconv.Atoi(args[1])
	if err != nil || iterations <= 0 {
		return fmt.Errorf("invalid iteration count")
	}
	var memory map[string]any
	if os.Getenv("SHERP_BENCH_MEMORY") == "1" {
		memory = map[string]any{}
	}
	if mode == "startup" {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		d, err := loadData()
		if err != nil {
			return err
		}
		db, err := openStore(path)
		if err != nil {
			return err
		}
		defer db.db.Close()
		// The client needs a well-formed token to read the application ID.
		b := newBot(cfg, d, db, offlineHTTP())
		if err := b.connect(offlineToken); err != nil {
			return err
		}
		commands := len(d.registration.Global) + len(d.registration.Guild)
		report := map[string]any{"guilds": len(cfg.General.GuildIDs), "commands": commands}
		if err := recordRSS(memory); err != nil {
			return err
		}
		runtime.KeepAlive(d)
		runtime.KeepAlive(b)
		report["rss_kib"] = memory["rss_kib"]
		return printJSON(report)
	}

	var work workload
	if err := loadJSON(os.DirFS("benchmarks"), "workloads.json", &work); err != nil {
		return err
	}
	check := uint64(0)
	var elapsed time.Duration
	switch mode {
	case "verify", "static", "course":
		d, err := loadData()
		if err != nil {
			return err
		}
		if mode == "verify" {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			return verify(d, work, len(cfg.General.GuildIDs) > 0)
		}
		if mode == "static" {
			start := time.Now()
			for i := 0; i < iterations; i++ {
				if d.staticReply(work.Static[i%len(work.Static)]) != "" {
					check++
				}
			}
			elapsed = time.Since(start)
		} else {
			start := time.Now()
			for i := 0; i < iterations; i++ {
				query := work.Course[i%len(work.Course)]
				if strings.HasPrefix(d.courseReply(query[0], query[1], query[2]), "**") {
					check++
				}
			}
			elapsed = time.Since(start)
		}
		if err := recordRSS(memory); err != nil {
			return err
		}
		runtime.KeepAlive(d)
	case "rank":
		input := rankInput()
		start := time.Now()
		for i := 0; i < iterations; i++ {
			ranked := rankScores(input, 100001)
			entry := ranked[i%len(ranked)]
			check += entry.User + uint64(entry.rank)
		}
		elapsed = time.Since(start)
		if err := recordRSS(memory); err != nil {
			return err
		}
		runtime.KeepAlive(input)
	case "board":
		db, err := openStore(path)
		if err != nil {
			return err
		}
		defer db.db.Close()
		start := time.Now()
		for i := range uint64(iterations) {
			for _, step := range work.Board {
				found, err := boardBenchmarkStep(db, step, i)
				if err != nil {
					return err
				}
				check += found
			}
		}
		elapsed = time.Since(start)
		if err := recordRSS(memory); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown benchmark %q", mode)
	}
	version, _, _ := sqlite3.Version()
	return printJSON(map[string]any{"elapsed_ns": elapsed.Nanoseconds(), "check": check, "sqlite": version, "rss_kib": memory["rss_kib"]})
}

// offlineToken is well formed, so Disgo can read an application ID from it.
const offlineToken = "MTIzNDU2Nzg5.offline.token"

// offlineHTTP answers the GET /gateway request that Disgo makes while it
// builds a client. Every other request fails without leaving the machine.
func offlineHTTP() *http.Client {
	return &http.Client{Transport: offlineGateway{}}
}

type offlineGateway struct{}

func (offlineGateway) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/gateway") {
		return nil, fmt.Errorf("offline: %s %s", r.Method, r.URL.Path)
	}
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"url":"wss://gateway.discord.gg"}`)), Request: r,
	}, nil
}

func recordRSS(result map[string]any) error {
	if result == nil {
		return nil
	}
	stats, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(stats), "\n") {
		if value, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			var kib int
			if _, err := fmt.Sscan(value, &kib); err != nil {
				return err
			}
			result["rss_kib"] = kib
			return nil
		}
	}
	return fmt.Errorf("VmRSS is missing from /proc/self/status")
}

func rankInput() []score {
	items := make([]score, 1000)
	for i := range items {
		items[i] = score{User: uint64(i) + 1000, Points: int64((i*73)%61) - 30}
	}
	return items
}

func printJSON(output any) error {
	return json.NewEncoder(os.Stdout).Encode(output)
}

func verify(d *data, work workload, hasGuilds bool) error {
	static, course := make([]string, 0, len(work.Static)), make([]string, 0, len(work.Course))
	for _, input := range work.Static {
		static = append(static, d.staticReply(input))
	}
	for _, input := range work.Course {
		course = append(course, d.courseReply(input[0], input[1], input[2]))
	}
	ranked := make([][3]int64, 0, 1001)
	for _, entry := range rankScores(rankInput(), 100001) {
		ranked = append(ranked, [3]int64{int64(entry.User), entry.Points, int64(entry.rank)})
	}
	names := func(commands []slashCommand) []string {
		result := make([]string, 0, len(commands))
		for _, command := range commands {
			result = append(result, command.Name)
		}
		return result
	}
	guild, global := names(d.registration.Guild), names(d.registration.Global)
	if !hasGuilds {
		global = append(global, guild...)
		guild = []string{}
	}
	return printJSON(map[string]any{"static": static, "course": course, "rank": ranked, "guild": guild, "global": global})
}

func boardBenchmarkStep(db *store, step boardStep, i uint64) (uint64, error) {
	board, guild := "onphone", uint64(42)
	if i%2 == 1 {
		board, guild = "ban", 43
	}
	id := 1000 + i*4 + step.Message
	user := step.User + (i%64)*16
	var author *uint64
	if !step.BotAuthor {
		value := uint64(7000) + i%64
		author = &value
	}
	switch step.Action {
	case "add":
		return 0, db.addReaction(board, guild, id, author, user)
	case "remove":
		return 0, db.removeReactions(board, id, &user)
	case "clear":
		return 0, db.removeReactions(board, id, nil)
	case "publish":
		return 0, db.publish(board, guild, id, author, boardPost{id + 1000000, 203, "⭐"})
	case "forget":
		return 0, db.forgetMessage(board, id)
	case "read-post":
		post, err := db.getPost(board, id)
		if post == nil {
			return 0, err
		}
		return post.ID, err
	case "delete-post":
		return 0, db.deletePost(board, id)
	default:
		return 0, fmt.Errorf("unknown board action %q", step.Action)
	}
}
