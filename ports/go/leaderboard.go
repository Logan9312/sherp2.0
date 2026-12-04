package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	dg "github.com/bwmarrin/discordgo"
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
	if guild == "" {
		return r.send("Leaderboards only work in a server.", nil, nil, r.interaction != nil)
	}
	if b.store == nil {
		return r.send("The leaderboard is unavailable.", nil, nil, r.interaction != nil)
	}
	brd := b.cfg.boards()[0]
	if strings.HasPrefix(command, "wos") {
		brd = b.cfg.boards()[1]
	}
	var me uint64
	if strings.HasSuffix(command, "position") {
		me = parseID(r.user().ID)
	}
	scores, err := b.store.scores(brd.key, parseID(guild))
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
		id := formatID(entry.User)
		name := "<@" + id + ">"
		if member, err := b.session.State.Member(guild, id); err == nil && member.User != nil {
			name = markdown.Replace(member.DisplayName())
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
	embed := &dg.MessageEmbed{
		Title: title, Color: brd.color, Description: header + "\n\n" + body,
		Footer: &dg.MessageEmbedFooter{Text: "Reacting costs 1 · reactors get +2 if the message makes the " + brd.label + " · its author gets 1 per reaction"},
	}
	if me == 0 || r.interaction != nil {
		return r.send("", []*dg.MessageEmbed{embed}, nil, me != 0)
	}
	dm, err := b.session.UserChannelCreate(formatID(me))
	if err == nil {
		_, err = b.session.ChannelMessageSendEmbed(dm.ID, embed)
	}
	var rest *dg.RESTError
	if !errors.As(err, &rest) || rest.Response.StatusCode != http.StatusForbidden {
		return err
	}
	response, err := b.session.ChannelMessageSendComplex(r.channel(), &dg.MessageSend{
		Content:   "I couldn't DM you. Use `/" + command + "` to see your position privately.",
		Reference: r.message.Reference(), AllowedMentions: &dg.MessageAllowedMentions{},
	})
	if err == nil {
		time.AfterFunc(15*time.Second, func() {
			report(b.session.ChannelMessageDelete(r.channel(), response.ID))
		})
	}
	return err
}
