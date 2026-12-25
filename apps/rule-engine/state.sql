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
-- The request, its original binding and the poll obligation commit together.
-- Prior receipt-only records cannot grant new retry or cancellation rights.
CREATE TABLE IF NOT EXISTS dispatch (
    decision TEXT PRIMARY KEY REFERENCES decisions(id), binding TEXT NOT NULL,
    content TEXT NOT NULL, due INTEGER, attempts INTEGER DEFAULT 0,
    withdraw INTEGER DEFAULT 0, last_error TEXT
);
CREATE INDEX IF NOT EXISTS dispatch_due ON dispatch(due) WHERE due IS NOT NULL;
-- Multiple live rules may select the same message for the same RA recipient.
CREATE TABLE IF NOT EXISTS ra_wakes (
    request TEXT PRIMARY KEY, decision TEXT NOT NULL UNIQUE REFERENCES decisions(id), source TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS interests (
    decision TEXT, rule TEXT, revision INTEGER,
    PRIMARY KEY(decision,rule,revision)
);
CREATE TABLE IF NOT EXISTS coverage (
    rule TEXT PRIMARY KEY, revision INTEGER, checked_ms INTEGER,
    complete INTEGER, question TEXT
);
-- A matching reply and a timer firing are distinct facts. Only the former
-- follows a question across a deadline edit.
CREATE TABLE IF NOT EXISTS answers (
    rule TEXT PRIMARY KEY, revision INTEGER NOT NULL, decision TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS migrations(name TEXT PRIMARY KEY);
-- One non-reusable reservation per authorized event and preview scope. Only
-- a reference to the operator-provisioned material is sent to model-use.
CREATE TABLE IF NOT EXISTS inference (
    request TEXT PRIMARY KEY, decision TEXT NOT NULL, rule TEXT NOT NULL,
    mode TEXT NOT NULL, grant_id TEXT NOT NULL, binding TEXT NOT NULL,
    signature TEXT NOT NULL, state TEXT NOT NULL, usage TEXT,
    created_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS inference_budget ON inference(grant_id,mode);
CREATE INDEX IF NOT EXISTS inference_decision ON inference(decision,mode);
