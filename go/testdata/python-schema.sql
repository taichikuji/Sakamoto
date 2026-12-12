-- Exact CREATE TABLE literals from Python 5d1039043b9af082cbcb14f169cab223f788e858.
CREATE TABLE IF NOT EXISTS command_analytics (
        day TEXT NOT NULL,
        command_name TEXT NOT NULL,
        success_count INTEGER NOT NULL DEFAULT 0,
        failure_count INTEGER NOT NULL DEFAULT 0,
        PRIMARY KEY (day, command_name)
    );

CREATE TABLE IF NOT EXISTS steam_links (
                    discord_id INTEGER PRIMARY KEY,
                    steam_id TEXT NOT NULL
                );

CREATE TABLE IF NOT EXISTS lobby_generator (
                    guild_id INTEGER PRIMARY KEY,
                    channel_id INTEGER NOT NULL
                );

CREATE TABLE IF NOT EXISTS lobby_active (
                    channel_id INTEGER PRIMARY KEY
                );

CREATE TABLE IF NOT EXISTS honeypot_channels (
                    guild_id INTEGER PRIMARY KEY,
                    channel_id INTEGER NOT NULL
                );

CREATE TABLE IF NOT EXISTS honeypot_log_channels (
                    guild_id INTEGER PRIMARY KEY,
                    channel_id INTEGER NOT NULL
                );

CREATE TABLE IF NOT EXISTS votekick_bans (
                    channel_id INTEGER NOT NULL,
                    member_id INTEGER NOT NULL,
                    expires_at REAL NOT NULL,
                    previous_connect INTEGER,
                    PRIMARY KEY (channel_id, member_id)
                );
