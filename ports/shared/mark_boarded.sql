-- board, message ID, guild ID, nullable author ID
INSERT OR IGNORE INTO messages (board, message_id, guild_id, author_id)
VALUES (?1, ?2, ?3, ?4);

INSERT INTO scores (board, guild_id, user_id, score)
SELECT m.board, m.guild_id, r.user_id, 2
FROM messages m JOIN reactions r ON r.board = ?1 AND r.message_id = ?2
WHERE m.board = ?1 AND m.message_id = ?2 AND m.boarded = 0 AND r.active = 1
UNION ALL
SELECT board, guild_id, author_id,
    (SELECT COUNT(*) FROM reactions WHERE board = ?1 AND message_id = ?2 AND active = 1)
FROM messages
WHERE board = ?1 AND message_id = ?2 AND boarded = 0 AND author_id IS NOT NULL
ON CONFLICT (board, guild_id, user_id) DO UPDATE SET score = score + excluded.score;

SELECT rowid FROM reactions
WHERE board = ?1 AND message_id = ?2 AND active = 1
    AND EXISTS (SELECT 1 FROM messages WHERE board = ?1 AND message_id = ?2 AND boarded = 0);
UPDATE reactions SET backer = 1 WHERE rowid = ?1;

SELECT rowid FROM messages WHERE board = ?1 AND message_id = ?2 AND boarded = 0;
UPDATE messages SET boarded = 1 WHERE rowid = ?1;
