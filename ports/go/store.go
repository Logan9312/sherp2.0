package main

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Logan9312/sherp2.0/ports/shared"
	_ "github.com/mattn/go-sqlite3"
)

const (
	putPost    = `INSERT OR REPLACE INTO board_posts (board, message_id, post_id, channel_id, emoji) VALUES (?, ?, ?, ?, ?)`
	deletePost = `DELETE FROM board_posts WHERE board = ? AND message_id = ?`
)

type boardPost struct {
	ID, Channel uint64
	Emoji       string
}
type score struct {
	User   uint64
	Points int64
}

type statement struct {
	compiled *sql.Stmt
	args     int
}
type store struct {
	db                        *sql.DB
	add, remove, mark, forget []statement
}

func openStore(path string) (*store, error) {
	dsn := path
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return nil, err
		}
		dsn = "file:" + url.PathEscape(path)
	}
	db, err := sql.Open("sqlite3", dsn+"?_txlock=immediate&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	schema, err := shared.Files.ReadFile("schema.sql")
	if err == nil {
		_, err = db.Exec(string(schema))
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &store{db: db}
	for _, script := range []struct {
		file   string
		target *[]statement
	}{
		{"add_reaction.sql", &s.add},
		{"remove_reactions.sql", &s.remove},
		{"mark_boarded.sql", &s.mark},
		{"forget_pending.sql", &s.forget},
	} {
		if *script.target, err = prepareScript(db, script.file); err != nil {
			db.Close()
			return nil, err
		}
	}
	return s, nil
}

var parameter = regexp.MustCompile(`\?([1-5])\b`)

func prepareScript(db *sql.DB, name string) ([]statement, error) {
	source, err := shared.Files.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var result []statement
	for _, part := range strings.Split(string(source), ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n := 0
		for _, match := range parameter.FindAllStringSubmatch(part, -1) {
			idx, _ := strconv.Atoi(match[1])
			n = max(n, idx)
		}
		compiled, err := db.Prepare(part)
		if err != nil {
			return nil, err
		}
		result = append(result, statement{compiled, n})
	}
	return result, nil
}

func runStatements(tx *sql.Tx, statements []statement, args ...any) error {
	for _, stmt := range statements {
		if _, err := tx.Stmt(stmt.compiled).Exec(args[:stmt.args]...); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) transaction(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) addReaction(board string, guild, msg uint64, author *uint64, user uint64) error {
	return s.transaction(func(tx *sql.Tx) error {
		return runStatements(tx, s.add, board, msg, guild, author, user)
	})
}

func (s *store) removeReactions(board string, msg uint64, user *uint64) error {
	return s.transaction(func(tx *sql.Tx) error {
		return runStatements(tx, s.remove, board, msg, user)
	})
}

func (s *store) publish(board string, guild, msg uint64, author *uint64, post boardPost) error {
	return s.transaction(func(tx *sql.Tx) error {
		if _, err := tx.Exec(putPost, board, msg, post.ID, post.Channel, post.Emoji); err != nil {
			return err
		}
		return runStatements(tx, s.mark, board, msg, guild, author)
	})
}

func (s *store) forgetMessage(board string, msg uint64) error {
	return s.transaction(func(tx *sql.Tx) error {
		return runStatements(tx, s.forget, board, msg)
	})
}

func (s *store) getPost(board string, msg uint64) (*boardPost, error) {
	var post boardPost
	err := s.db.QueryRow("SELECT post_id, channel_id, emoji FROM board_posts WHERE board = ? AND message_id = ?", board, msg).
		Scan(&post.ID, &post.Channel, &post.Emoji)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &post, err
}

func (s *store) deletePost(board string, msg uint64) error {
	_, err := s.db.Exec(deletePost, board, msg)
	return err
}

func (s *store) scores(board string, guild uint64) ([]score, error) {
	rows, err := s.db.Query("SELECT user_id, score FROM scores WHERE board = ? AND guild_id = ? ORDER BY score DESC, user_id ASC", board, guild)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scores := []score{}
	for rows.Next() {
		var entry score
		if err := rows.Scan(&entry.User, &entry.Points); err != nil {
			return nil, fmt.Errorf("read score: %w", err)
		}
		scores = append(scores, entry)
	}
	return scores, rows.Err()
}
