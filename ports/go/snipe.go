package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	dg "github.com/bwmarrin/discordgo"
)

type savedAttachment struct {
	name    string
	content []byte
}

type deletedMessage struct {
	message *dg.Message
	files   []savedAttachment
	expires time.Time
}

func (b *bot) captureDeleted(m *dg.Message) {
	if m.Author == nil {
		return
	}
	record := deletedMessage{message: m}
	files := make([]savedAttachment, len(m.Attachments))
	var downloads sync.WaitGroup
	for i, file := range m.Attachments {
		downloads.Add(1)
		go func() {
			defer downloads.Done()
			data, err := b.download(file.ProxyURL)
			if err != nil {
				data, err = b.download(file.URL)
			}
			if err != nil {
				report(err)
				return
			}
			files[i] = savedAttachment{file.Filename, data}
		}()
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
	resp, err := b.client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("attachment download HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func (b *bot) removeDeleted(channel, id string) {
	remaining := slices.DeleteFunc(b.deleted[channel], func(record deletedMessage) bool {
		return record.message.ID == id
	})
	if len(remaining) == 0 {
		delete(b.deleted, channel)
	} else {
		b.deleted[channel] = remaining
	}
}

func messageAuthor(m *dg.Message) (string, string) {
	name, avatar := m.Author.DisplayName(), m.Author.AvatarURL("")
	if m.Member != nil {
		if m.Member.Nick != "" {
			name = m.Member.Nick
		}
		member := *m.Member
		member.User, member.GuildID = m.Author, m.GuildID
		avatar = member.AvatarURL("")
	}
	return name, avatar
}

func (b *bot) snipe(r *request) error {
	if r.interaction != nil {
		if err := r.deferReply(); err != nil {
			return err
		}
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
		embeds := []*dg.MessageEmbed{{Description: m.Content, Color: 0x00ff00, Author: &dg.MessageEmbedAuthor{
			Name: name + "(" + m.Author.Username + ")", IconURL: avatar,
		}}}
		var files []*dg.File
		for _, file := range record.files {
			files = append(files, &dg.File{Name: file.name, Reader: bytes.NewReader(file.content)})
			if len(embeds) < 10 {
				embeds = append(embeds, &dg.MessageEmbed{Image: &dg.MessageEmbedImage{URL: "attachment://" + file.name}})
			}
		}
		if err := r.send("", embeds, files, false); err != nil {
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

// discordgo limits its cache per channel. Keep a second limit across channels.
func (b *bot) remember(m *dg.Message) {
	b.forgetRecent(m.ID)
	b.recent = append(b.recent, [2]string{m.ChannelID, m.ID})
	if len(b.recent) > 1000 {
		oldest := b.recent[0]
		_ = b.session.State.MessageRemove(&dg.Message{ChannelID: oldest[0], ID: oldest[1]})
		b.recent = b.recent[1:]
	}
}

func (b *bot) forgetRecent(id string) {
	b.recent = slices.DeleteFunc(b.recent, func(item [2]string) bool { return item[1] == id })
}
