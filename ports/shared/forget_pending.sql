-- board, message ID
INSERT INTO scores (board, guild_id, user_id, score)
SELECT m.board, m.guild_id, r.user_id, 1
FROM messages m JOIN reactions r ON r.board = ?1 AND r.message_id = ?2
WHERE m.board = ?1 AND m.message_id = ?2 AND m.boarded = 0
ON CONFLICT (board, guild_id, user_id) DO UPDATE SET score = score + excluded.score;

SELECT rowid FROM reactions WHERE board = ?1 AND message_id = ?2
    AND EXISTS (SELECT 1 FROM messages WHERE board = ?1 AND message_id = ?2 AND boarded = 0);
DELETE FROM reactions WHERE rowid = ?1;

SELECT rowid FROM messages WHERE board = ?1 AND message_id = ?2 AND boarded = 0;
DELETE FROM messages WHERE rowid = ?1;
