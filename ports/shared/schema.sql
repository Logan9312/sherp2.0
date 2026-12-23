CREATE TABLE IF NOT EXISTS scores (
    board TEXT NOT NULL,
    guild_id INTEGER NOT NULL,
    user_id INTEGER NOT NULL,
    score INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (board, guild_id, user_id)
);

CREATE TABLE IF NOT EXISTS messages (
    board TEXT NOT NULL,
    message_id INTEGER NOT NULL,
    guild_id INTEGER NOT NULL,
    author_id INTEGER,
    boarded INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (board, message_id)
);

CREATE TABLE IF NOT EXISTS reactions (
    board TEXT NOT NULL,
    message_id INTEGER NOT NULL,
    user_id INTEGER NOT NULL,
    backer INTEGER NOT NULL DEFAULT 0,
    active INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (board, message_id, user_id)
);

CREATE TABLE IF NOT EXISTS board_posts (
    board TEXT NOT NULL,
    message_id INTEGER NOT NULL,
    post_id INTEGER NOT NULL,
    channel_id INTEGER NOT NULL,
    emoji TEXT NOT NULL,
    PRIMARY KEY (board, message_id)
);
