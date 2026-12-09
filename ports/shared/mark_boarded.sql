-- board, message ID, guild ID, nullable author ID
INSERT OR IGNORE INTO messages (board, message_id, guild_id, author_id)
VALUES (?1, ?2, ?3, ?4);

INSERT INTO scores (board, guild_id, user_id, score)
SELECT m.board, m.guild_id, r.user_id, 2
FROM messages m JOIN reactions r USING (board, message_id)
WHERE m.board = ?1 AND m.message_id = ?2 AND m.boarded = 0 AND r.active = 1
UNION ALL
SELECT m.board, m.guild_id, m.author_id, COUNT(r.user_id)
FROM messages m LEFT JOIN reactions r
    ON r.board = m.board AND r.message_id = m.message_id AND r.active = 1
WHERE m.board = ?1 AND m.message_id = ?2 AND m.boarded = 0 AND m.author_id IS NOT NULL
GROUP BY m.board, m.guild_id, m.author_id
ON CONFLICT (board, guild_id, user_id) DO UPDATE SET score = score + excluded.score;

UPDATE reactions SET backer = 1
WHERE board = ?1 AND message_id = ?2 AND active = 1
    AND EXISTS (SELECT 1 FROM messages WHERE board = ?1 AND message_id = ?2 AND boarded = 0);

UPDATE messages SET boarded = 1 WHERE board = ?1 AND message_id = ?2 AND boarded = 0;
