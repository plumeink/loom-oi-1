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

const METHODS: [&str; 13] = [
    "execute",
    "list_programs",
    "get_program",
    "save_program",
    "test_program",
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
    registration: Mutex<()>,
}
impl Host {
    fn new(db: Connection, grants: Value) -> Result<Self> {
        db.execute_batch("PRAGMA journal_mode=WAL;
        CREATE TABLE IF NOT EXISTS revisions(id TEXT, rev TEXT, doc TEXT,PRIMARY KEY(id,rev));
        CREATE TABLE IF NOT EXISTS heads(id TEXT PRIMARY KEY,latest TEXT,registered TEXT,deleted INTEGER DEFAULT 0);
        CREATE TABLE IF NOT EXISTS authors(id TEXT PRIMARY KEY, actor TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS child_states(parent TEXT,n INTEGER,status TEXT NOT NULL,PRIMARY KEY(parent,n));
        UPDATE child_states SET status='unknown' WHERE status='running';
        CREATE TABLE IF NOT EXISTS runs(id TEXT PRIMARY KEY,actor TEXT,program TEXT,revision TEXT,signature TEXT,status TEXT,output TEXT);
        CREATE TABLE IF NOT EXISTS children(parent TEXT,n INTEGER,name TEXT,request TEXT,result TEXT,PRIMARY KEY(parent,n));
        UPDATE runs SET status='unknown' WHERE status='running';")?;
        Ok(Self {
            controls: continuous::Controls::new(&db)?,
            db: Mutex::new(db),
            grants,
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
    fn save(&self, a: &Value, actor: &str) -> Result<Value> {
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
        let schema = &a["schema"];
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
        tx.commit()?;
        Ok(json!({"id":id,"revision":rev}))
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
    ) -> Result<Value> {
        let _guard = self.registration.lock().unwrap();
        let id = field(a, "id")?;
        let mut actions = self.registered()?;
        actions.retain(|x| x["name"] != id);
        let mut rev = None;
        if publish {
            let r = field(a, "revision")?;
            let doc = self.program(id, Some(r), false)?;
            if let Some(deps) = doc["dependencies"].as_object() {
                for (name, target) in deps {
                    ensure!(
                        target.is_object()
                            && self.grants[id][name] == *target
                            && target["expected_source"]["app"] != "code-mode"
                            && ["service", "action"]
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
        let changed = self.db.lock().unwrap().execute(
            "UPDATE heads SET registered=? WHERE id=? AND deleted=0",
            params![rev, id],
        )?;
        ensure!(changed == 1, "registration target unavailable");
        Ok(json!({"id":id,"revision":rev,"registration":reply}))
    }
    fn list(&self, programs: bool, args: &Value, actor: &str) -> Result<Value> {
        let start = args["cursor"].as_i64().unwrap_or(0);
        let db = self.db.lock().unwrap();
        let mut rows = Vec::new();
        if programs {
            let mut q=db.prepare("SELECT id,latest,registered FROM heads JOIN authors USING(id) WHERE actor=? AND deleted=0 AND instr(id,?)>0 ORDER BY id LIMIT 51 OFFSET ?")?;
            for row in q.query_map(params![actor,args["query"].as_str().unwrap_or(""),start],|r|Ok(json!({"id":r.get::<_,String>(0)?,"revision":r.get::<_,String>(1)?,"registered":r.get::<_,Option<String>>(2)?})))?{rows.push(row?)}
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
            items.push(json!({"index":index,"name":name,"request_id":f["call_id"],"service":f["service"],"action":f["action"],"source":f["expected_source"],"status":state.as_deref().unwrap_or("unknown"),"result_ref":out.map(|_|format!("execution:{parent}/{index}"))}));
        }
        Ok(items.into())
    }
    fn dispatch(self: &Arc<Self>, f: &Value, cancel: Arc<AtomicBool>) -> Result<Value> {
        let id = field(f, "call_id")?;
        let name = field(f, "handler")?;
        let a = &f["input"];
        let actor = field(&f["context"], "access_identity")?;
        if matches!(
            name,
            "get_program"
                | "publish_program"
                | "unpublish_program"
                | "delete_program"
                | "test_program"
        ) {
            Self::author(&self.db.lock().unwrap(), field(a, "id")?, actor)?;
        }
        match name {
            "start_program" | "update_program" | "get_program_state" | "stop_program" => {
                return self.control(f);
            }
            "save_program" => return self.save(a, actor),
            "get_program" => return self.program(field(a, "id")?, a["revision"].as_str(), false),
            "list_programs" | "list_executions" => {
                return self.list(name == "list_programs", a, actor);
            }
            "publish_program" | "unpublish_program" => {
                return self.activate(a, name == "publish_program", id, &cancel);
            }
            "delete_program" => {
                let _guard = self.registration.lock().unwrap();
                let changed=self.db.lock().unwrap().execute("UPDATE heads SET deleted=1 WHERE id=?1 AND registered IS NULL AND NOT EXISTS(SELECT 1 FROM runs WHERE program=?1 AND status IN('running','unknown')) AND NOT EXISTS(SELECT 1 FROM operations WHERE program=?1 AND active=1)",[field(a,"id")?])?;
                ensure!(changed == 1, "program published, missing or in flight");
                return Ok(json!({"deleted":true}));
            }
            _ => {}
        }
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
        let test = name == "test_program";
        let temporary = name == "execute";
        // Pin admission and the running row under the registration lock.
        // Release before executing so a revision switch does not wait on I/O.
        let admission = if temporary {
            None
        } else {
            Some(self.registration.lock().unwrap())
        };
        let doc = if temporary {
            json!({"code":field(a,"code")?,"id":"","revision":digest(&a["code"])})
        } else if test {
            self.program(field(a, "id")?, a["revision"].as_str(), false)?
        } else {
            self.program(name, f["context"]["action_revision"].as_str(), true)?
        };
        let input = if temporary || test {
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
        let pure = !temporary && !test && input.get("__program_revision").is_some();
        if pure {
            ensure!(
                input["__program_revision"] == rev,
                "program revision changed"
            );
        }
        let program = doc["id"].as_str().unwrap_or("");
        self.db.lock().unwrap().execute(
            "INSERT INTO runs VALUES(?,?,?,?,?,'running',NULL)",
            params![id, actor, program, rev, signature],
        )?;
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
                ensure!(!pure, "pinned decisions cannot call dependencies");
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
                    frame["target"] = "service".into();
                    for k in ["service", "action", "expected_source"] {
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
                Ok(json!({"execution_id":id,"revision":rev,"result":v,"children":children}))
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
        self.db.lock().unwrap().execute(
            "UPDATE runs SET status=?,output=? WHERE id=?",
            params![status, output.as_ref().ok().map(Value::to_string), id],
        )?;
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
