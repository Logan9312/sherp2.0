package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

type savedAttachment struct {
	name    string
	content []byte
}

type deletedMessage struct {
	message discord.Message
	files   []savedAttachment
	expires time.Time
}

func (b *bot) captureDeleted(m discord.Message) {
	record := deletedMessage{message: m}
	files := make([]savedAttachment, len(m.Attachments))
	var downloads sync.WaitGroup
	for i, file := range m.Attachments {
		downloads.Go(func() {
			data, err := b.download(file.ProxyURL)
			if err != nil {
				data, err = b.download(file.URL)
			}
			if err != nil {
				report(err)
				return
			}
			files[i] = savedAttachment{file.Filename, data}
		})
	}
	downloads.Wait()
	record.files = slices.DeleteFunc(files, func(file savedAttachment) bool { return file.name == "" })
	ttl := time.Duration(b.cfg.Snipe.Timer * float64(time.Second))
	record.expires = time.Now().Add(ttl)
	b.deletedMu.Lock()
	b.deleted[m.ChannelID] = append(b.deleted[m.ChannelID], record)
	b.deletedMu.Unlock()
	time.AfterFunc(ttl, func() {
		b.deletedMu.Lock()
		defer b.deletedMu.Unlock()
		b.removeDeleted(m.ChannelID, m.ID)
	})
}

func (b *bot) download(url string) ([]byte, error) {
	resp, err := b.http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("attachment download HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func (b *bot) removeDeleted(channel, id snowflake.ID) {
	remaining := slices.DeleteFunc(b.deleted[channel], func(record deletedMessage) bool {
		return record.message.ID == id
	})
	if len(remaining) == 0 {
		delete(b.deleted, channel)
	} else {
		b.deleted[channel] = remaining
	}
}

func messageAuthor(m discord.Message) (string, string) {
	if m.Member == nil {
		return m.Author.EffectiveName(), m.Author.EffectiveAvatarURL()
	}
	member := *m.Member
	member.User, member.GuildID = m.Author, idOrZero(m.GuildID)
	return member.EffectiveName(), member.EffectiveAvatarURL()
}

func (b *bot) snipe(r *request) error {
	if err := r.deferReply(); err != nil {
		return err
	}
	b.snipeMu.Lock()
	defer b.snipeMu.Unlock()
	channel := r.channel()
	b.deletedMu.Lock()
	records := slices.Clone(b.deleted[channel])
	b.deletedMu.Unlock()
	sent := false
	for _, record := range records {
		if time.Now().After(record.expires) {
			continue
		}
		m := record.message
		name, avatar := messageAuthor(m)
		message := discord.MessageCreate{Embeds: []discord.Embed{{Description: m.Content, Color: 0x00ff00, Author: &discord.EmbedAuthor{
			Name: name + "(" + m.Author.Username + ")", IconURL: avatar,
		}}}}
		for _, file := range record.files {
			message.Files = append(message.Files, &discord.File{Name: file.name, Reader: bytes.NewReader(file.content)})
			if len(message.Embeds) < 10 {
				message.Embeds = append(message.Embeds, discord.Embed{Image: &discord.EmbedResource{URL: "attachment://" + file.name}})
			}
		}
		if err := r.send(message, false); err != nil {
			return err
		}
		sent = true
		b.deletedMu.Lock()
		b.removeDeleted(channel, m.ID)
		b.deletedMu.Unlock()
	}
	if !sent {
		return r.text("Nothing found!")
	}
	return nil
}

// recentMessages caps Disgo's message cache at the newest 1000 messages,
// matching discord.py's default max_messages.
type recentMessages struct {
	mu     sync.Mutex
	caches cache.Caches
	order  []messageKey
}

type messageKey struct{ channel, message snowflake.ID }

const maxCachedMessages = 1000

// admit is the message cache policy. Disgo calls it before storing a message.
func (c *recentMessages) admit(m discord.Message) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, cached := c.caches.Message(m.ChannelID, m.ID); cached {
		return true
	}
	c.order = append(c.order, messageKey{m.ChannelID, m.ID})
	if len(c.order) > maxCachedMessages {
		oldest := c.order[0]
		c.order = slices.Delete(c.order, 0, 1)
		c.caches.RemoveMessage(oldest.channel, oldest.message)
	}
	return true
}

func (c *recentMessages) forget(id snowflake.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order = slices.DeleteFunc(c.order, func(key messageKey) bool { return key.message == id })
}
