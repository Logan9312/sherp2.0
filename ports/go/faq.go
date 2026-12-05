package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/disgoorg/disgo/discord"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const faqError = "Failed to reach the FAQ sheet. Please try again later."

type sheet struct {
	client *http.Client
	base   string
	title  string
	id     int
	mu     sync.Mutex
}

func openSheet(address string, client *http.Client) (*sheet, error) {
	location, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	_, tail, ok := strings.Cut(location.Path, "/spreadsheets/d/")
	id, _, _ := strings.Cut(tail, "/")
	if !ok || id == "" {
		return nil, fmt.Errorf("invalid Google Sheets URL")
	}
	key, err := os.ReadFile("sherp-service-account-key.json")
	if err != nil {
		return nil, err
	}
	credentials, err := google.JWTConfigFromJSON(key, "https://www.googleapis.com/auth/spreadsheets")
	if err != nil {
		return nil, err
	}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, client)
	auth := credentials.Client(ctx)
	auth.Timeout = client.Timeout
	s := &sheet{base: "https://sheets.googleapis.com/v4/spreadsheets/" + url.PathEscape(id), client: auth}
	var metadata struct {
		Sheets []struct {
			Properties struct {
				Title          string
				SheetID, Index int
			}
		}
	}
	if err := s.request(http.MethodGet, "?fields=sheets(properties(sheetId,title,index))", nil, &metadata); err != nil {
		return nil, err
	}
	for _, tab := range metadata.Sheets {
		if tab.Properties.Index == 0 {
			s.title = "'" + strings.ReplaceAll(tab.Properties.Title, "'", "''") + "'"
			s.id = tab.Properties.SheetID
			return s, nil
		}
	}
	return nil, fmt.Errorf("no worksheet found")
}

func (s *sheet) request(method, path string, body, result any) error {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequest(method, s.base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("Sheets API HTTP %d", resp.StatusCode)
	}
	if result != nil {
		decoder := json.NewDecoder(resp.Body)
		decoder.UseNumber()
		return decoder.Decode(result)
	}
	return nil
}

type faqRecord struct {
	Question, Answer, Prefix string
	Row                      int
}

func (s *sheet) records() ([]faqRecord, error) {
	var response struct{ Values [][]any }
	if err := s.request(http.MethodGet, "/values/"+url.PathEscape(s.title)+"?valueRenderOption=FORMATTED_VALUE", nil, &response); err != nil {
		return nil, err
	}
	if len(response.Values) == 0 {
		return nil, nil
	}
	header := make([]string, 0, len(response.Values[0]))
	for _, value := range response.Values[0] {
		header = append(header, cellText(value))
	}
	question, answer, prefix := slices.Index(header, "Question"), slices.Index(header, "Answer"), slices.Index(header, "Prefix")
	if min(question, answer, prefix) < 0 {
		return nil, fmt.Errorf("FAQ sheet is missing a heading")
	}
	cell := func(row []any, col int) string {
		if col >= len(row) {
			return ""
		}
		return cellText(row[col])
	}
	records := make([]faqRecord, 0, len(response.Values)-1)
	for i, row := range response.Values[1:] {
		records = append(records, faqRecord{cell(row, question), cell(row, answer), cell(row, prefix), i + 2})
	}
	return records, nil
}

func cellText(value any) string {
	switch value {
	case nil:
		return ""
	case true:
		return "True"
	case false:
		return "False"
	default:
		return fmt.Sprint(value)
	}
}

func (b *bot) faqAdmin(r *request) bool {
	member := r.event.Member()
	if member == nil || b.cfg.FAQ.AdminRole == "" {
		return false
	}
	// discord.py returns the lowest matching role in the guild's role order.
	var admin *discord.Role
	for role := range b.client.Caches.Roles(r.guild()) {
		if role.Name == b.cfg.FAQ.AdminRole && (admin == nil || roleBefore(role, *admin)) {
			admin = &role
		}
	}
	return admin != nil && slices.Contains(member.RoleIDs, admin.ID)
}

// roleBefore orders roles by position, then by ID, as discord.py does.
func roleBefore(a, b discord.Role) bool {
	if a.Position != b.Position {
		return a.Position < b.Position
	}
	return a.ID < b.ID
}

func (b *bot) faqCommand(r *request) error {
	action, options := r.action(), r.options()
	write := action != "list" && action != "search"
	if write && !b.faqAdmin(r) {
		return r.text("You do not have permission to modify the faq sheet!")
	}
	s := b.faq
	if s == nil {
		return r.text(faqError)
	}
	if err := r.deferReply(); err != nil {
		return err
	}
	if write {
		content, err := s.write(action, options)
		if err != nil {
			report(err)
			content = faqError
		}
		return r.text(content)
	}
	records, err := s.records()
	if err != nil {
		report(err)
		return r.text(faqError)
	}
	prefix := options.String("prefix")
	embed := discord.Embed{Title: "Frequently Asked Questions", Color: 0x00ff00}
	for _, record := range records {
		if action == "list" || prefix == record.Prefix {
			embed.Fields = append(embed.Fields, discord.EmbedField{
				Name: fmt.Sprintf("**%s** (prefix: %s)", record.Question, record.Prefix), Value: record.Answer,
			})
		}
	}
	if action == "search" && len(embed.Fields) == 0 {
		return r.text("No questions with that prefix exist! Try using `/faq list` to see available prefixes.")
	}
	return r.embed(embed)
}

func (s *sheet) write(action string, options discord.SlashCommandInteractionData) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	records, err := s.records()
	if err != nil {
		return "", err
	}
	prefix := options.String("prefix")
	var row int
	for _, record := range records {
		if record.Prefix == prefix {
			row = record.Row
			break
		}
	}
	switch action {
	case "new":
		if row != 0 {
			return "Prefix already exists!", nil
		}
		category, ok := options.OptString("category")
		if !ok {
			category = "General"
		}
		body := map[string]any{"values": [][]any{{options.String("question"), options.String("answer"), 1, category, prefix}}}
		path := "/values/" + url.PathEscape(s.title) + ":append?valueInputOption=RAW"
		return "Added new question to faq sheet!", s.request(http.MethodPost, path, body, nil)
	case "delete":
		if row == 0 {
			return "Prefix not found!", nil
		}
		dimension := map[string]any{"sheetId": s.id, "dimension": "ROWS", "startIndex": row - 1, "endIndex": row}
		body := map[string]any{"requests": []any{map[string]any{"deleteDimension": map[string]any{"range": dimension}}}}
		return "Deleted question from faq sheet!", s.request(http.MethodPost, ":batchUpdate", body, nil)
	case "edit":
		if row == 0 {
			return "Prefix not found!", nil
		}
		var updates []map[string]any
		for _, field := range []struct{ name, column string }{{"question", "A"}, {"answer", "B"}, {"category", "D"}} {
			if value, ok := options.OptString(field.name); ok {
				updates = append(updates, map[string]any{
					"range": fmt.Sprintf("%s!%s%d", s.title, field.column, row), "values": [][]string{{value}},
				})
			}
		}
		if len(updates) != 0 {
			body := map[string]any{"valueInputOption": "RAW", "data": updates}
			err = s.request(http.MethodPost, "/values:batchUpdate", body, nil)
		}
		return "Edited question from faq sheet!", err
	default:
		return "", fmt.Errorf("unknown FAQ command")
	}
}
