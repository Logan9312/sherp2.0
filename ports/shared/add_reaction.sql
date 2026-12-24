-- board, message ID, guild ID, nullable author ID, reactor ID
INSERT OR IGNORE INTO messages (board, message_id, guild_id, author_id)
VALUES (?1, ?2, ?3, ?4);

INSERT INTO scores (board, guild_id, user_id, score)
SELECT m.board, m.guild_id, ?5, -1
FROM messages m LEFT JOIN reactions r
    ON r.board = m.board AND r.message_id = m.message_id AND r.user_id = ?5
WHERE m.board = ?1 AND m.message_id = ?2 AND m.boarded = 0 AND r.user_id IS NULL
UNION ALL
SELECT m.board, m.guild_id, m.author_id, 1
FROM messages m LEFT JOIN reactions r
    ON r.board = m.board AND r.message_id = m.message_id AND r.user_id = ?5
WHERE m.board = ?1 AND m.message_id = ?2 AND m.boarded = 1
    AND m.author_id IS NOT NULL AND COALESCE(r.active, 0) = 0
ON CONFLICT (board, guild_id, user_id) DO UPDATE SET score = score + excluded.score;

INSERT INTO reactions (board, message_id, user_id)
VALUES (?1, ?2, ?5)
ON CONFLICT (board, message_id, user_id) DO UPDATE SET active = 1 WHERE active = 0;
