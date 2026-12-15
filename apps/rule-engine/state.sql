PRAGMA journal_mode=WAL;
PRAGMA synchronous=FULL;
CREATE TABLE IF NOT EXISTS owner(identity TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS rules(
    id TEXT PRIMARY KEY, rev INTEGER NOT NULL, source TEXT NOT NULL,
    spec TEXT NOT NULL, state TEXT NOT NULL, history INTEGER, gap TEXT,
    removed INTEGER DEFAULT 0
);
CREATE TABLE IF NOT EXISTS receipts(
    action TEXT, request_id TEXT, signature TEXT NOT NULL, response TEXT NOT NULL,
    PRIMARY KEY(action,request_id)
);
CREATE TABLE IF NOT EXISTS streams(
    source TEXT PRIMARY KEY, start TEXT NOT NULL, cursor TEXT NOT NULL,
    subscription TEXT
);
CREATE TABLE IF NOT EXISTS inbox(
    source TEXT, event TEXT, previous TEXT NOT NULL, cursor TEXT NOT NULL,
    locator TEXT NOT NULL, contiguous INTEGER DEFAULT 0,
    PRIMARY KEY(source,event), UNIQUE(source,previous), UNIQUE(source,cursor)
);
CREATE TABLE IF NOT EXISTS jobs(
    rule TEXT, revision INTEGER, event TEXT, locator TEXT NOT NULL,
    PRIMARY KEY(rule,revision,event)
);
CREATE TABLE IF NOT EXISTS decisions(
    id TEXT PRIMARY KEY, rule TEXT, revision INTEGER, event TEXT,
    evidence TEXT, signature TEXT, handler TEXT, effect TEXT,
    reason TEXT, status TEXT, receipt TEXT, updated INTEGER
);
CREATE TABLE IF NOT EXISTS waits(
    decision TEXT PRIMARY KEY, rule TEXT, revision INTEGER,
    event TEXT, locator TEXT, retry_ms INTEGER, deadline_ms INTEGER
);
CREATE INDEX IF NOT EXISTS decisions_lookup ON decisions(rule,event);
CREATE INDEX IF NOT EXISTS pending ON jobs(rule,revision);
