-- board, message ID, guild ID, nullable author ID, reactor ID
INSERT OR IGNORE INTO messages (board, message_id, guild_id, author_id)
VALUES (?1, ?2, ?3, ?4);

INSERT INTO scores (board, guild_id, user_id, score)
SELECT board, guild_id, ?5, -1
FROM messages
WHERE board = ?1 AND message_id = ?2 AND boarded = 0
    AND NOT EXISTS (SELECT 1 FROM reactions WHERE board = ?1 AND message_id = ?2 AND user_id = ?5)
UNION ALL
SELECT board, guild_id, author_id, 1
FROM messages
WHERE board = ?1 AND message_id = ?2 AND boarded = 1 AND author_id IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM reactions WHERE board = ?1 AND message_id = ?2 AND user_id = ?5 AND active = 1)
ON CONFLICT (board, guild_id, user_id) DO UPDATE SET score = score + excluded.score;

INSERT INTO reactions (board, message_id, user_id)
VALUES (?1, ?2, ?5)
ON CONFLICT (board, message_id, user_id) DO UPDATE SET active = 1 WHERE active = 0;
