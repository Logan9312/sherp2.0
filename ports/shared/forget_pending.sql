-- board, message ID
INSERT INTO scores (board, guild_id, user_id, score)
SELECT m.board, m.guild_id, r.user_id, 1
FROM messages m JOIN reactions r USING (board, message_id)
WHERE m.board = ?1 AND m.message_id = ?2 AND m.boarded = 0
ON CONFLICT (board, guild_id, user_id) DO UPDATE SET score = score + excluded.score;

DELETE FROM reactions WHERE board = ?1 AND message_id = ?2
    AND EXISTS (SELECT 1 FROM messages WHERE board = ?1 AND message_id = ?2 AND boarded = 0);

DELETE FROM messages WHERE board = ?1 AND message_id = ?2 AND boarded = 0;
