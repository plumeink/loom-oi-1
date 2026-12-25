use super::sandbox;
use anyhow::{Context, Result, bail, ensure};
use rusqlite::{Connection, OptionalExtension, params};
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use std::{
    collections::HashMap,
    io::{self, BufRead, Write},
    path::PathBuf,
    sync::{
        Arc, Mutex,
        atomic::{AtomicBool, Ordering},
        mpsc,
    },
    time::{Duration, Instant},
};

#[path = "continuous.rs"]
mod continuous;

const METHODS: [&str; 14] = [
    "execute",
    "list_programs",
    "get_program",
    "save_program",
    "test_program",
    "run_program",
    "publish_program",
    "unpublish_program",
    "delete_program",
    "list_executions",
    "start_program",
    "update_program",
    "get_program_state",
    "stop_program",
];
fn field<'a>(v: &'a Value, key: &str) -> Result<&'a str> {
    v[key]
        .as_str()
        .filter(|s| !s.is_empty())
        .with_context(|| format!("missing {key}"))
}
fn digest(v: &Value) -> String {
    format!("{:x}", Sha256::digest(v.to_string()))
}

// Lua division always returns a float. Treat exactly representable integral
// results like 4.0 as the JSON number 4, without rounding adjacent large IDs.
fn same_result(actual: &Value, expected: &Value) -> bool {
    match (actual, expected) {
        (Value::Array(a), Value::Array(b)) => {
            a.len() == b.len() && a.iter().zip(b).all(|(x, y)| same_result(x, y))
        }
        (Value::Object(a), Value::Object(b)) => {
            a.len() == b.len()
                && a.iter()
                    .all(|(k, v)| b.get(k).is_some_and(|w| same_result(v, w)))
        }
        (Value::Number(a), Value::Number(b)) if a.is_f64() != b.is_f64() => {
            let (integer, decimal) = if a.is_f64() { (b, a) } else { (a, b) };
            integer
                .as_i64()
                .is_some_and(|i| i.unsigned_abs() < 1 << 53 && decimal.as_f64() == Some(i as f64))
        }
        _ => actual == expected,
    }
}
fn send(frame: Value) -> Result<()> {
    let mut out = io::stdout().lock();
    let line = frame.to_string();
    ensure!(line.len() < 1 << 20, "worker output limit");
    writeln!(out, "{line}")?;
    out.flush()?;
    Ok(())
}
fn validate(schema: &Value, data: &Value) -> Result<()> {
    ensure!(
        schema.is_object() && jsonschema::validator_for(schema)?.is_valid(data),
        "invalid program input or output"
    );
    Ok(())
}

// An OIS retry carries a new call_id, but preserves its service-scoped key.
// A library operation and its receipt commit together, even across restarts.
struct Receipt<'a> {
    id: &'a str,
    actor: &'a str,
    signature: &'a str,
}
impl Receipt<'_> {
    fn save(&self, db: &Connection, result: &Value) -> Result<()> {
        db.execute(
            "INSERT INTO runs VALUES(?,?,?,?,?,'completed',?)",
            params![
                self.id,
                self.actor,
                field(result, "id")?,
                result["revision"].as_str().unwrap_or(""),
                self.signature,
                result.to_string()
            ],
        )?;
        Ok(())
    }
}

// Keep typed refusals separate from timeouts and malformed receipts. Do not
// echo arbitrary error text from dependencies into a program's public error.
#[derive(Debug)]
struct Refusal(Value);
impl std::fmt::Display for Refusal {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "request failed: {}", self.0["code"])
    }
}
impl std::error::Error for Refusal {}

struct Host {
    controls: continuous::Controls,
    db: Mutex<Connection>,
    pending: Mutex<HashMap<String, mpsc::Sender<Value>>>,
    active: Mutex<HashMap<String, Arc<AtomicBool>>>,
    grants: Value,
    pure_library: bool,
    registration: Mutex<()>,
}
impl Host {
    fn new(db: Connection, grants: Value, pure_library: bool) -> Result<Self> {
        db.execute_batch("PRAGMA journal_mode=WAL;
        CREATE TABLE IF NOT EXISTS revisions(id TEXT, rev TEXT, doc TEXT,PRIMARY KEY(id,rev));
        CREATE TABLE IF NOT EXISTS heads(id TEXT PRIMARY KEY,latest TEXT,registered TEXT,deleted INTEGER DEFAULT 0);
        CREATE TABLE IF NOT EXISTS authors(id TEXT PRIMARY KEY, actor TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS program_checks(id TEXT, rev TEXT, sample TEXT, passed INTEGER NOT NULL,
            execution TEXT NOT NULL, PRIMARY KEY(id,rev,sample));
        CREATE TABLE IF NOT EXISTS child_states(parent TEXT,n INTEGER,status TEXT NOT NULL,PRIMARY KEY(parent,n));
        UPDATE child_states SET status='unknown' WHERE status='running';
        CREATE TABLE IF NOT EXISTS runs(id TEXT PRIMARY KEY,actor TEXT,program TEXT,revision TEXT,signature TEXT,status TEXT,output TEXT);
        CREATE TABLE IF NOT EXISTS children(parent TEXT,n INTEGER,name TEXT,request TEXT,result TEXT,PRIMARY KEY(parent,n));
        UPDATE runs SET status='unknown' WHERE status='running';")?;
        Ok(Self {
            controls: continuous::Controls::new(&db)?,
            db: Mutex::new(db),
            grants,
            pure_library,
            pending: Mutex::default(),
            active: Mutex::default(),
            registration: Mutex::default(),
        })
    }
    fn request(&self, frame: Value, cancel: &AtomicBool) -> Result<Value> {
        self.request_until(frame, cancel, Instant::now() + Duration::from_secs(75))
    }
    fn request_until(&self, frame: Value, cancel: &AtomicBool, until: Instant) -> Result<Value> {
        let id = field(&frame, "call_id")?.to_string();
        let (tx, rx) = mpsc::channel();
        ensure!(!cancel.load(Ordering::Acquire), "cancelled");
        self.pending.lock().unwrap().insert(id.clone(), tx);
        let outcome = (|| {
            send(frame)?;

            loop {
                match rx.recv_timeout(Duration::from_millis(100)) {
                    Ok(mut r) if r["type"] == "result" => return Ok(r["result"].take()),
                    Ok(mut r) if r["type"] == "error" => {
                        return Err(Refusal(r["error"].take()).into());
                    }
                    Ok(r) => bail!("request failed: {}", r["error"]["code"]),
                    Err(mpsc::RecvTimeoutError::Disconnected) => bail!("host gone"),
                    _ => {}
                }
                ensure!(
                    Instant::now() < until && !cancel.load(Ordering::Acquire),
                    "request interrupted; outcome unknown"
                );
            }
        })();
        self.pending.lock().unwrap().remove(&id);
        outcome
    }
    fn program(&self, id: &str, revision: Option<&str>, active: bool) -> Result<Value> {
        let db = self.db.lock().unwrap();
        let (current, registered): (String, Option<String>) = db.query_row(
            "SELECT latest,registered FROM heads WHERE id=? AND deleted=0",
            [id],
            |r| Ok((r.get(0)?, r.get(1)?)),
        )?;
        let rev = if active {
            let effective = registered.as_deref().context("not published")?;
            ensure!(
                revision.is_none_or(|r| r == effective),
                "binding revision changed"
            );
            effective
        } else {
            revision.unwrap_or(&current)
        };
        let raw: String = db.query_row(
            "SELECT doc FROM revisions WHERE id=? AND rev=?",
            [id, rev],
            |r| r.get(0),
        )?;
        let mut doc: Value = serde_json::from_str(&raw)?;
        doc["revision"] = rev.into();
        doc["registered"] = registered.into();
        Ok(doc)
    }
    fn author(db: &Connection, id: &str, actor: &str) -> Result<()> {
        ensure!(
            db.query_row(
                "SELECT EXISTS(SELECT 1 FROM authors WHERE id=? AND actor=?)",
                [id, actor],
                |r| r.get::<_, bool>(0)
            )?,
            "program unavailable"
        );
        Ok(())
    }
    fn save(&self, a: &Value, actor: &str, receipt: Option<Receipt<'_>>) -> Result<Value> {
        let id = field(a, "id")?;
        ensure!(
            id.len() <= 64
                && id
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b"_-".contains(&b))
                && !METHODS.contains(&id),
            "invalid or reserved id"
        );
        let code = field(a, "code")?;
        sandbox::validate(code)?;
        let personal_schema = json!({"input":{"type":"object"},"output":{"type":"object"}});
        let schema = if self.pure_library {
            ensure!(
                id.as_bytes()[0].is_ascii_alphanumeric()
                    && field(a, "description")?.len() <= 1024
                    && a.get("dependencies").is_none()
                    && a.get("schema").is_none(),
                "expected an alphanumeric initial, a short description and no external bindings"
            );
            &personal_schema
        } else {
            &a["schema"]
        };
        for s in [&schema["input"], &schema["output"]] {
            ensure!(s.is_object(), "input and output schema required");
            jsonschema::validator_for(s)?;
        }
        ensure!(
            a["dependencies"].is_object() || a["dependencies"].is_null(),
            "dependencies must be an object"
        );
        let doc = json!({"id":id,"code":code,"description":field(a,"description")?,"schema":schema,"dependencies":a["dependencies"]});
        let mut db = self.db.lock().unwrap();
        let tx = db.transaction()?;
        tx.execute(
            "INSERT INTO authors VALUES(?,?) ON CONFLICT DO NOTHING",
            [id, actor],
        )?;
        Self::author(&tx, id, actor)?;
        let prev: Option<String> = tx
            .query_row("SELECT latest FROM heads WHERE id=?", [id], |r| r.get(0))
            .optional()?;
        ensure!(
            prev.as_deref() == a["expected_revision"].as_str(),
            "stale program revision"
        );
        let rev = digest(&json!([prev, doc]));
        tx.execute(
            "INSERT INTO revisions VALUES(?,?,?)",
            params![id, rev, doc.to_string()],
        )?;
        tx.execute("INSERT INTO heads(id,latest) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET latest=excluded.latest,deleted=0",[id,&rev])?;
        let result = json!({"id":id,"revision":rev});
        if let Some(op) = receipt {
            op.save(&tx, &result)?;
        }
        tx.commit()?;
        Ok(result)
    }
    fn registered(&self) -> Result<Vec<Value>> {
        let db = self.db.lock().unwrap();
        let mut q=db.prepare("SELECT doc,rev FROM revisions r JOIN heads h USING(id) WHERE h.registered=r.rev AND h.deleted=0")?;
        q.query_map([],|r|Ok((r.get::<_,String>(0)?,r.get::<_,String>(1)?)))?.map(|row|{
            let (raw,rev)=row?;let v:Value=serde_json::from_str(&raw)?;
            Ok(json!({"name":v["id"],"description":v["description"],"input_schema":v["schema"]["input"],"revision":rev}))
        }).collect()
    }
    fn activate(
        &self,
        a: &Value,
        publish: bool,
        request: &str,
        cancel: &AtomicBool,
        receipt: Option<Receipt<'_>>,
    ) -> Result<Value> {
        let id = field(a, "id")?;
        let mut actions = self.registered()?;
        actions.retain(|x| x["name"] != id);
        let mut rev = None;
        if publish {
            let r = field(a, "revision")?;
            let doc = self.program(id, Some(r), false)?;
            if self.pure_library {
                ensure!(
                    self.program(id, None, false)?["revision"] == r,
                    "stale program revision"
                );
                let passed: Option<i64> = self.db.lock().unwrap().query_row(
                    "SELECT MIN(passed) FROM program_checks WHERE id=? AND rev=?",
                    params![id, r],
                    |row| row.get(0),
                )?;
                ensure!(
                    passed == Some(1),
                    "test this revision with expected results before publishing; all tested inputs must pass"
                );
            }
            if let Some(deps) = doc["dependencies"].as_object() {
                for (name, target) in deps {
                    ensure!(
                        target.is_object()
                            && self.grants[id][name] == *target
                            && target["expected_source"]["app"] != "code-mode"
                            && ["instance_ref", "action"]
                                .iter()
                                .all(|k| field(target, k).is_ok())
                            && ["channel", "app", "action"].iter().all(|k| field(
                                &target["expected_source"],
                                k
                            )
                            .is_ok()),
                        "unapproved dependency"
                    );
                }
            }
            actions.push(json!({"name":id,"description":doc["description"],"input_schema":doc["schema"]["input"],"revision":r}));
            rev = Some(r);
        }
        let reply = self.request(
            json!({"type":"register_actions","call_id":format!("reg-{request}"),"actions":actions}),
            cancel,
        )?;
        ensure!(reply["registered"] == true, "registration not confirmed");
        let mut db = self.db.lock().unwrap();
        let tx = db.transaction()?;
        let changed = tx.execute(
            "UPDATE heads SET registered=? WHERE id=? AND deleted=0",
            params![rev, id],
        )?;
        ensure!(changed == 1, "registration target unavailable");
        let mut result = json!({"id":id,"revision":rev,"registration":reply});
        if self.pure_library {
            result["active"] = rev.is_some().into();
            result["scope"] = "personal".into();
        }
        if let Some(op) = receipt {
            op.save(&tx, &result)?;
        }
        tx.commit()?;
        Ok(result)
    }
    fn list(&self, programs: bool, args: &Value, actor: &str) -> Result<Value> {
        let start = args["cursor"].as_i64().unwrap_or(0);
        let db = self.db.lock().unwrap();
        let mut rows = Vec::new();
        // A status query never enumerates the library or fetches the program
        // document. Only revisions already known to the caller are checked.
        if programs && let Some(pins) = args.get("status_for") {
            let pins = pins.as_array().context("revisions required")?;
            ensure!(
                self.pure_library
                    && (1..=50).contains(&pins.len())
                    && args.get("query").is_none()
                    && args.get("cursor").is_none(),
                "provide up to 50 personal revisions without a query or cursor"
            );
            let mut q = db.prepare(
                "SELECT coalesce(h.registered=r.rev,0),h.latest=r.rev,count(c.sample),coalesce(sum(c.passed),0)
                 FROM heads h JOIN authors a USING(id) JOIN revisions r USING(id)
                 LEFT JOIN program_checks c ON c.id=h.id AND c.rev=r.rev
                 WHERE a.actor=? AND h.deleted=0 AND h.id=? AND r.rev=?
                 GROUP BY h.id,r.rev")?;
            for pin in pins {
                let id = field(pin, "id")?;
                let rev = field(pin, "revision")?;
                if let Some(row) = q
                    .query_row([actor, id, rev], |r| {
                        Ok(
                            json!({"id":id, "revision":rev, "active":r.get::<_,bool>(0)?,
                        "latest":r.get::<_,bool>(1)?, "samples":r.get::<_,i64>(2)?,
                        "passed":r.get::<_,i64>(3)?}),
                        )
                    })
                    .optional()?
                {
                    rows.push(row);
                }
            }
            return Ok(json!({"items":rows}));
        }
        if programs {
            // An unpublished edit must not change what callers discover about
            // the still-active tool. get_program can fetch either revision.
            let mut q = db.prepare(
                "SELECT id,latest,registered,substr(json_extract(doc,'$.description'),1,256)
                FROM heads JOIN authors USING(id) JOIN revisions USING(id)
                WHERE actor=?1 AND deleted=0 AND rev=coalesce(registered,latest)
                AND (instr(id,?2)>0 OR instr(json_extract(doc,'$.description'),?2)>0)
                ORDER BY id LIMIT 51 OFFSET ?3",
            )?;
            for row in q.query_map(params![actor,args["query"].as_str().unwrap_or(""),start],|r|Ok(json!({"id":r.get::<_,String>(0)?,"revision":r.get::<_,String>(1)?,"registered":r.get::<_,Option<String>>(2)?,"description":r.get::<_,String>(3)?})))?{rows.push(row?)}
        } else {
            let mut q=db.prepare("SELECT id,program,revision,status FROM runs WHERE actor=?1 AND (?2 IS NULL OR program=?2) ORDER BY rowid DESC LIMIT 51 OFFSET ?3")?;
            for row in q.query_map(params![actor,args["program_id"].as_str(),start],|r|Ok(json!({"execution_id":r.get::<_,String>(0)?,"program_id":r.get::<_,String>(1)?,"revision":r.get::<_,String>(2)?,"status":r.get::<_,String>(3)?})))?{rows.push(row?)}
        }
        if !programs {
            for row in &mut rows {
                let id = field(row, "execution_id")?;
                let children = Self::children(&db, id)?;
                let result_ref = if row["status"] == "completed" {
                    Some(format!("execution:{id}"))
                } else {
                    None
                };
                row["children"] = children;
                row["result_ref"] = result_ref.into();
            }
        }
        let next = (rows.len() > 50).then_some(start + 50);
        rows.truncate(50);
        Ok(json!({"items":rows,"next_cursor":next}))
    }
    fn children(db: &Connection, parent: &str) -> Result<Value> {
        let mut q=db.prepare("SELECT c.n,c.name,c.request,s.status,c.result FROM children c LEFT JOIN child_states s USING(parent,n) WHERE c.parent=? ORDER BY c.n")?;
        let mut items = Vec::new();
        for row in q.query_map([parent], |r| {
            Ok((
                r.get::<_, i64>(0)?,
                r.get::<_, String>(1)?,
                r.get::<_, String>(2)?,
                r.get::<_, Option<String>>(3)?,
                r.get::<_, Option<String>>(4)?,
            ))
        })? {
            let (index, name, raw, state, out) = row?;
            let f: Value = serde_json::from_str(&raw)?;
            items.push(json!({"index":index,"name":name,"request_id":f["call_id"],"instance_ref":f["instance_ref"],"action":f["action"],"source":f["expected_source"],"status":state.as_deref().unwrap_or("unknown"),"result_ref":out.map(|_|format!("execution:{parent}/{index}"))}));
        }
        Ok(items.into())
    }
    fn dispatch(self: &Arc<Self>, f: &Value, cancel: Arc<AtomicBool>) -> Result<Value> {
        let call_id = field(f, "call_id")?;
        let name = field(f, "handler")?;
        let a = &f["input"];
        let actor = field(&f["context"], "access_identity")?;
        let key = if self.pure_library {
            f["context"]["idempotency_key"]
                .as_str()
                .filter(|v| !v.is_empty())
                .map(|k| digest(&json!([actor, f["context"]["instance_ref"], k])))
        } else {
            None
        };
        let id = key.as_deref().unwrap_or(call_id);
        let test = name == "test_program";
        let run = name == "run_program";
        if self.pure_library {
            ensure!(
                !METHODS.contains(&name)
                    || matches!(
                        name,
                        "get_program"
                            | "list_programs"
                            | "save_program"
                            | "test_program"
                            | "run_program"
                            | "publish_program"
                            | "unpublish_program"
                    ),
                "action unavailable for a pure library"
            );
            if test {
                field(a, "revision")?;
                ensure!(
                    a["input"].is_object() && a["expected"].is_object() && a.get("mocks").is_none(),
                    "give an input object and an independently expected object"
                );
            }
            if !METHODS.contains(&name) {
                Self::author(&self.db.lock().unwrap(), name, actor)?;
                field(&f["context"], "action_revision")?;
            }
        }
        if matches!(
            name,
            "get_program"
                | "publish_program"
                | "unpublish_program"
                | "delete_program"
                | "test_program"
                | "run_program"
        ) {
            Self::author(&self.db.lock().unwrap(), field(a, "id")?, actor)?;
        }
        match name {
            "start_program" | "update_program" | "get_program_state" | "stop_program" => {
                return self.control(f);
            }
            "get_program" => return self.program(field(a, "id")?, a["revision"].as_str(), false),
            "list_programs" | "list_executions" => {
                return self.list(name == "list_programs", a, actor);
            }
            "delete_program" => {
                let _guard = self.registration.lock().unwrap();
                let changed=self.db.lock().unwrap().execute("UPDATE heads SET deleted=1 WHERE id=?1 AND registered IS NULL AND NOT EXISTS(SELECT 1 FROM runs WHERE program=?1 AND status IN('running','unknown')) AND NOT EXISTS(SELECT 1 FROM operations WHERE program=?1 AND active=1)",[field(a,"id")?])?;
                ensure!(changed == 1, "program published, missing or in flight");
                return Ok(json!({"deleted":true}));
            }
            _ => {}
        }
        // Serialize admissions with publication; release before running Lua.
        let temporary = name == "execute";
        let admission = (!temporary).then(|| self.registration.lock().unwrap());
        let signature = digest(&json!([actor, name, a]));
        let prior: Option<(String, String, Option<String>)> = self
            .db
            .lock()
            .unwrap()
            .query_row(
                "SELECT signature,status,output FROM runs WHERE id=?",
                [id],
                |r| Ok((r.get(0)?, r.get(1)?, r.get(2)?)),
            )
            .optional()?;
        if let Some((old, status, output)) = prior {
            ensure!(old == signature, "request conflict");
            ensure!(status == "completed", "original execution {status}");
            return Ok(serde_json::from_str(&output.context("lost output")?)?);
        }
        let receipt = self.pure_library.then_some(Receipt {
            id,
            actor,
            signature: &signature,
        });
        match name {
            "save_program" => return self.save(a, actor, receipt),
            "publish_program" | "unpublish_program" => {
                return self.activate(a, name == "publish_program", call_id, &cancel, receipt);
            }
            _ => {}
        }
        let doc = if temporary {
            json!({"code":field(a,"code")?,"id":"","revision":digest(&a["code"])})
        } else if test {
            self.program(field(a, "id")?, a["revision"].as_str(), false)?
        } else if run {
            ensure!(a["input"].is_object(), "input object required");
            self.program(field(a, "id")?, Some(field(a, "revision")?), true)?
        } else {
            self.program(name, f["context"]["action_revision"].as_str(), true)?
        };
        if run || self.pure_library {
            ensure!(
                doc["dependencies"].is_null() || doc["dependencies"] == json!({}),
                "only dependency-free tools may run here"
            );
        }
        let input = if temporary || test || run {
            a.get("input").cloned().unwrap_or(json!({}))
        } else {
            a.clone()
        };
        if !temporary {
            validate(&doc["schema"]["input"], &input)?;
        }
        let rev = field(&doc, "revision")?;
        // A decision consumer can only *narrow* the existing Action grant.
        // Pin the immutable revision here as the service binding may outlive
        // a program upgrade between discovery and invocation.
        let pinned = !temporary && !test && !run && input.get("__program_revision").is_some();
        if pinned {
            ensure!(
                input["__program_revision"] == rev,
                "program revision changed"
            );
        }
        let pure = pinned || run || self.pure_library;
        let program = doc["id"].as_str().unwrap_or("");
        let check = (test && self.pure_library).then(|| digest(&input));
        {
            let mut db = self.db.lock().unwrap();
            let tx = db.transaction()?;
            tx.execute(
                "INSERT INTO runs VALUES(?,?,?,?,?,'running',NULL)",
                params![id, actor, program, rev, signature],
            )?;
            if let Some(sample) = &check {
                // Record before running. A crash or a runtime error cannot
                // turn a partially checked draft into a publishable tool.
                tx.execute(
                    "INSERT INTO program_checks VALUES (?,?,?,0,?)
                    ON CONFLICT(id,rev,sample) DO UPDATE SET passed=0,execution=excluded.execution",
                    params![program, rev, sample, id],
                )?;
            }
            tx.commit()?;
        }
        drop(admission);
        let host = self.clone();
        let deps = doc["dependencies"].clone();
        let mock = a["mocks"].clone();
        let parent = id.to_owned();
        let child_cancel = cancel.clone();
        let deadline = Instant::now() + Duration::from_secs(90);
        let program_key = program.to_string();
        let job = sandbox::Execution {
            cancelled: cancel,
            tools: if temporary {
                f["context"]["tools"]
                    .as_array()
                    .cloned()
                    .unwrap_or_default()
            } else {
                doc["dependencies"]
                    .as_object()
                    .into_iter()
                    .flatten()
                    .map(|(name, v)| json!({"name":name,"input_schema":v["input_schema"]}))
                    .collect()
            },
            call: Arc::new(move |n, tool, args| {
                ensure!(!pure, "pure programs cannot call dependencies");
                let child = format!("{parent}-{n}");
                ensure!(!child_cancel.load(Ordering::Acquire), "cancelled");
                let mut frame = json!({"type":"request","call_id":child,"parent_call_id":parent,"input":args,"target":"caller","action":tool});
                if !temporary && !test {
                    let binding = &deps[&tool];
                    ensure!(
                        binding.is_object() && host.grants[&program_key][&tool] == *binding,
                        "dependency denied"
                    );
                    ensure!(
                        binding["expected_source"]["app"] != "code-mode",
                        "recursive dependency"
                    );
                    if let Some(s) = binding.get("input_schema") {
                        validate(s, &frame["input"])?
                    }
                    frame["target"] = "instance".into();
                    for k in ["instance_ref", "action", "expected_source"] {
                        frame[k] = binding[k].clone();
                    }
                }
                host.db.lock().unwrap().execute(
                    "INSERT INTO children VALUES(?,?,?,?,NULL)",
                    params![parent, n, tool, frame.to_string()],
                )?;
                host.db.lock().unwrap().execute(
                    "INSERT INTO child_states VALUES(?,?,'running')",
                    params![parent, n],
                )?;
                let result = if test {
                    mock.get(&tool)
                        .cloned()
                        .context("test requires a mock dependency")
                } else {
                    host.request_until(frame, &child_cancel, deadline)
                };
                let state = match &result {
                    Ok(_) if test => "mocked",
                    Ok(v) if v.get("error").is_some() => "failed",
                    Ok(_) => "completed",
                    Err(_) if test => "denied",
                    Err(_) => "unknown",
                };
                {
                    let mut db = host.db.lock().unwrap();
                    let tx = db.transaction()?;
                    tx.execute(
                        "UPDATE children SET result=? WHERE parent=? AND n=?",
                        params![result.as_ref().ok().map(Value::to_string), parent, n],
                    )?;
                    tx.execute(
                        "UPDATE child_states SET status=? WHERE parent=? AND n=?",
                        params![state, parent, n],
                    )?;
                    tx.commit()?;
                }
                let result = result?;
                if !test
                    && !temporary
                    && let Some(s) = deps[&tool].get("output_schema")
                {
                    validate(s, &result)?
                }
                Ok(result)
            }),
        };
        let output = sandbox::execute(field(&doc, "code")?, &input, job).and_then(|v| {
            if !temporary {
                validate(&doc["schema"]["output"], &v)?
            }
            if test {
                let children = Self::children(&self.db.lock().unwrap(), id)?;
                let mut result =
                    json!({"execution_id":id,"revision":rev,"result":v,"children":children});
                if self.pure_library {
                    result["id"] = program.into();
                }
                if let Some(expected) = a.get("expected") {
                    result["passed"] = same_result(&v, expected).into();
                }
                Ok(result)
            } else if run {
                Ok(json!({"id":program,"execution_id":id,"revision":rev,"result":v}))
            } else {
                Ok(v)
            }
        });
        let uncertain: bool = self.db.lock().unwrap().query_row(
            "SELECT EXISTS(SELECT 1 FROM child_states WHERE parent=? AND status='unknown')",
            [id],
            |r| r.get(0),
        )?;
        let status = if uncertain && output.is_err() {
            "unknown"
        } else if output.is_ok() {
            "completed"
        } else {
            "interrupted"
        };
        let mut db = self.db.lock().unwrap();
        let tx = db.transaction()?;
        tx.execute(
            "UPDATE runs SET status=?,output=? WHERE id=?",
            params![status, output.as_ref().ok().map(Value::to_string), id],
        )?;
        if let Some(sample) = &check
            && output.as_ref().is_ok_and(|v| v["passed"] == true)
        {
            tx.execute("UPDATE program_checks SET passed=1 WHERE id=? AND rev=? AND sample=? AND execution=?",
                params![program,rev,sample,id])?;
        }
        tx.commit()?;
        output
    }
}

pub fn serve() -> Result<()> {
    let mut lines = io::stdin().lock().lines();
    let start: Value = serde_json::from_str(&lines.next().context("missing start")??)?;
    ensure!(
        start["protocol"] == 1 && start["type"] == "start",
        "unsupported worker protocol"
    );
    let dir = PathBuf::from(start["config"]["state_dir"].as_str().unwrap_or(".state"));
    std::fs::create_dir_all(&dir)?;
    let host = Arc::new(Host::new(
        Connection::open(dir.join("programs.sqlite"))?,
        start["config"]["approved_dependencies"].clone(),
        start["config"]
            .get("pure_library")
            .map(|v| v.as_bool().context("pure_library must be boolean"))
            .transpose()?
            .unwrap_or(false),
    )?);
    send(json!({"type":"ready","protocol":1,"handlers":METHODS}))?;
    let existing = host.registered()?;
    if !existing.is_empty() {
        let h = host.clone();
        std::thread::spawn(move || {
            let _guard = h.registration.lock().unwrap();
            // A publish or withdrawal may have won the race after ready.
            let Ok(current) = h.registered() else { return };
            if current != existing {
                return;
            }
            let _ = h.request(
                json!({"type":"register_actions","call_id":"restore","actions":current}),
                &AtomicBool::new(false),
            );
        });
    }
    for line in lines {
        let f: Value = serde_json::from_str(&line?)?;
        let id = f["call_id"].as_str().unwrap_or("").to_owned();
        match f["type"].as_str() {
            Some("stop" | "shutdown") => break,
            Some("revoke") => host.revoke(&f)?,
            Some("cancel") => {
                if let Some(token) = host.active.lock().unwrap().get(&id) {
                    token.store(true, Ordering::Release)
                }
            }
            Some("result" | "error") => {
                if let Some(ch) = host.pending.lock().unwrap().remove(&id) {
                    let _ = ch.send(f);
                }
            }
            Some("invoke") => {
                let mut active = host.active.lock().unwrap();
                if active.len() >= 8 || active.contains_key(&id) {
                    send(
                        json!({"type":"error","call_id":id,"error":{"code":"BUSY","message":"executor busy"}}),
                    )?;
                    continue;
                }
                let token = Arc::new(AtomicBool::new(false));
                active.insert(id.clone(), token.clone());
                let h = host.clone();
                std::thread::spawn(move || {
                    let reply = match h.dispatch(&f, token) {
                        Ok(v) => json!({"type":"result","call_id":id,"result":v}),
                        Err(e) => {
                            json!({"type":"error","call_id":id,"error":{"code":"PROGRAM_ERROR","message":e.to_string()}})
                        }
                    };
                    h.active.lock().unwrap().remove(&id);
                    let _ = send(reply);
                });
            }
            _ => bail!("unexpected worker frame"),
        }
    }
    Ok(())
}
