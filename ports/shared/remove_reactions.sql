-- board, message ID, nullable reactor ID (NULL clears all reactions)
INSERT INTO scores (board, guild_id, user_id, score)
SELECT m.board, m.guild_id, r.user_id, 1
FROM messages m JOIN reactions r ON r.board = ?1 AND r.message_id = ?2
WHERE m.board = ?1 AND m.message_id = ?2 AND m.boarded = 0
    AND r.active = 1 AND r.backer = 0 AND (?3 IS NULL OR r.user_id = ?3)
UNION ALL
SELECT m.board, m.guild_id, m.author_id, -COUNT(*)
FROM messages m JOIN reactions r ON r.board = ?1 AND r.message_id = ?2
WHERE m.board = ?1 AND m.message_id = ?2 AND m.boarded = 1 AND m.author_id IS NOT NULL
    AND r.active = 1 AND (?3 IS NULL OR r.user_id = ?3)
GROUP BY m.board, m.guild_id, m.author_id
ON CONFLICT (board, guild_id, user_id) DO UPDATE SET score = score + excluded.score;

SELECT rowid FROM reactions
WHERE board = ?1 AND message_id = ?2 AND active = 1 AND backer = 1
    AND (?3 IS NULL OR user_id = ?3)
    AND EXISTS (SELECT 1 FROM messages WHERE board = ?1 AND message_id = ?2);
UPDATE reactions SET active = 0 WHERE rowid = ?1;

SELECT rowid FROM reactions
WHERE board = ?1 AND message_id = ?2 AND active = 1 AND backer = 0
    AND (?3 IS NULL OR user_id = ?3)
    AND EXISTS (SELECT 1 FROM messages WHERE board = ?1 AND message_id = ?2);
DELETE FROM reactions WHERE rowid = ?1;
