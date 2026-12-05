package main

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

type rankedScore struct {
	score
	rank int
}

func rankScores(scores []score, include uint64) []rankedScore {
	scores = slices.Clone(scores)
	if include != 0 && !slices.ContainsFunc(scores, func(s score) bool { return s.User == include }) {
		scores = append(scores, score{User: include})
	}
	slices.SortFunc(scores, func(a, b score) int {
		if order := cmp.Compare(b.Points, a.Points); order != 0 {
			return order
		}
		return cmp.Compare(a.User, b.User)
	})
	rows := make([]rankedScore, 0, len(scores))
	rank := 0
	for i, entry := range scores {
		if i == 0 || entry.Points != scores[i-1].Points {
			rank = i + 1
		}
		rows = append(rows, rankedScore{entry, rank})
	}
	return rows
}

func points(n int64) string {
	number := strconv.FormatInt(n, 10)
	digits, negative := strings.CutPrefix(number, "-")
	if len(digits) > 3 {
		var out strings.Builder
		if negative {
			out.WriteByte('-')
		}
		for i, digit := range digits {
			if i > 0 && (len(digits)-i)%3 == 0 {
				out.WriteByte(',')
			}
			out.WriteRune(digit)
		}
		number = out.String()
	}
	if n == 1 || n == -1 {
		return number + " pt"
	}
	return number + " pts"
}

var markdown = strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "~", "\\~", "`", "\\`", "|", "\\|")

func isLeaderboard(name string) bool {
	return name == "leaderboard" || name == "wosleaderboard" || name == "position" || name == "wosposition"
}

func (b *bot) leaderboard(r *request, command string) error {
	guild := r.guild()
	private := r.event != nil
	if guild == 0 {
		return r.send(discord.MessageCreate{Content: "Leaderboards only work in a server."}, private)
	}
	if b.store == nil {
		return r.send(discord.MessageCreate{Content: "The leaderboard is unavailable."}, private)
	}
	brd := b.cfg.boards()[0]
	if strings.HasPrefix(command, "wos") {
		brd = b.cfg.boards()[1]
	}
	var me uint64
	if strings.HasSuffix(command, "position") {
		me = uint64(r.user().ID)
	}
	scores, err := b.store.scores(brd.key, uint64(guild))
	if err != nil {
		return err
	}
	ranked := rankScores(scores, me)
	title, header := brd.title, brd.emoji+" **Top 10**"
	window := ranked[:min(len(ranked), 10)]
	if me != 0 {
		index := slices.IndexFunc(ranked, func(s rankedScore) bool { return s.User == me })
		entry := ranked[index]
		title = "Your " + title + " Position"
		header = fmt.Sprintf("%s You are **#%d** of %d with **%s**.", brd.emoji, entry.rank, len(ranked), points(entry.Points))
		window = ranked[max(0, index-5):min(len(ranked), index+6)]
	}
	lines := make([]string, 0, len(window))
	for _, entry := range window {
		name := "<@" + formatID(entry.User) + ">"
		if member, ok := b.client.Caches.Member(guild, snowflake.ID(entry.User)); ok {
			name = markdown.Replace(member.EffectiveName())
		}
		if me == entry.User {
			lines = append(lines, fmt.Sprintf("**%d. %s — %s** ← you", entry.rank, name, points(entry.Points)))
		} else {
			lines = append(lines, fmt.Sprintf("**%d.** %s — %s", entry.rank, name, points(entry.Points)))
		}
	}
	body := "No scores yet."
	if len(lines) != 0 {
		body = strings.Join(lines, "\n")
	}
	embed := discord.Embed{
		Title: title, Color: brd.color, Description: header + "\n\n" + body,
		Footer: &discord.EmbedFooter{Text: "Reacting costs 1 · reactors get +2 if the message makes the " + brd.label + " · its author gets 1 per reaction"},
	}
	if me == 0 || r.event != nil {
		return r.send(discord.MessageCreate{Embeds: []discord.Embed{embed}}, me != 0)
	}
	err = b.sendDM(snowflake.ID(me), embed)
	if restStatus(err) != http.StatusForbidden {
		return err
	}
	rest := b.client.Rest
	m := r.message
	response, err := rest.CreateMessage(m.ChannelID, discord.MessageCreate{
		Content:          "I couldn't DM you. Use `/" + command + "` to see your position privately.",
		MessageReference: &discord.MessageReference{MessageID: &m.ID, ChannelID: &m.ChannelID},
		AllowedMentions:  &discord.AllowedMentions{},
	})
	if err == nil {
		time.AfterFunc(15*time.Second, func() {
			report(rest.DeleteMessage(m.ChannelID, response.ID))
		})
	}
	return err
}
