//! The worker owns timing and device I/O. Lua receives a bounded observation,
//! never an execution grant, an unmediated device or a long-lived VM.
use super::*;
#[path = "selection.rs"]
mod selection;
use std::{
    sync::{Condvar, atomic::AtomicU64},
    time::{SystemTime, UNIX_EPOCH},
};

fn millis() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_millis() as u64
}
fn positive(v: &Value, k: &str) -> Result<u64> {
    v[k].as_u64()
        .filter(|n| *n > 0)
        .with_context(|| format!("missing or invalid {k}"))
}
fn has(list: &Value, name: &str) -> bool {
    list.as_array().is_some_and(|v| v.iter().any(|s| s == name))
}

// Only these bounded primitives can leave Lua. The host fills in device identity,
// control generation, layout, frame and step. Both OIC and the device recheck.
fn propose(d: &Value, grant: &Value) -> Result<Option<Value>> {
    let (keys, motion, click) = (d.get("keys"), d.get("move"), d.get("click"));
    if keys.is_none() && motion.is_none() && click.is_none() {
        ensure!(d.get("duration_ms").is_none(), "duration requires an input");
        return Ok(None);
    }
    let duration = positive(d, "duration_ms")?;
    ensure!(
        d["done"] != true
            && duration <= positive(grant, "max_duration_ms")?
            && grant["read_only"] != true,
        "input exceeds grant"
    );
    let mut step = json!({"duration_ms":duration});
    if let Some(v) = click {
        let button = v.as_str().context("click")?;
        ensure!(
            keys.is_none() && motion.is_none() && has(&grant["buttons"], button),
            "click must be separate and authorized"
        );
        step["click"] = v.clone();
    }
    if let Some(v) = keys {
        let chord = v.as_array().context("keys")?;
        ensure!(
            (1..=4).contains(&chord.len())
                && chord
                    .iter()
                    .enumerate()
                    .all(|(i, k)| k.as_str().is_some_and(|s| has(&grant["keys"], s))
                        && !chord[..i].contains(k)),
            "invalid key chord"
        );
        step["keys"] = v.clone();
    }
    if let Some(v) = motion {
        let dx = v["dx"].as_i64().context("dx")?;
        let dy = v["dy"].as_i64().context("dy")?;
        let limit = positive(grant, "max_move")?;
        ensure!(
            v.as_object().is_some_and(|m| m.len() == 2)
                && (dx != 0 || dy != 0)
                && dx.unsigned_abs().max(dy.unsigned_abs()) <= limit,
            "invalid displacement"
        );
        step["move"] = v.clone();
    }
    Ok(Some(step))
}

// A progress cursor compares snapshots. It does not promise a frame log.
fn progress(mut report: Value, request: &Value, stored_round: &Value) -> Result<Value> {
    if let Some(after) = request.get("after") {
        let after = after.as_u64().context("invalid progress cursor")?;
        let rounds = report["rounds"].as_u64().unwrap_or_default();
        report["advanced"] = (rounds > after).into();
        report["coalesced"] = rounds.saturating_sub(after).saturating_sub(1).into();
        report["persisted_through"] = stored_round.clone();
    }
    Ok(report)
}

pub(super) struct Controls {
    live: Mutex<HashMap<String, Arc<Session>>>,
    serial: AtomicU64,
}
struct Session {
    data: Mutex<Progress>,
    wake: Condvar,
    quit: Arc<AtomicBool>,
}
struct Progress {
    grant: Value,
    intent: Value,
    report: Value,
    requested: Option<&'static str>,
    updates: HashMap<String, String>,
}
impl Controls {
    pub(super) fn new(db: &Connection) -> Result<Self> {
        db.execute_batch(
            "CREATE TABLE IF NOT EXISTS operations(
            id TEXT PRIMARY KEY,actor TEXT NOT NULL,signature TEXT NOT NULL,
            program TEXT NOT NULL,active INTEGER NOT NULL,report TEXT NOT NULL);
            UPDATE operations SET active=0, report=json_set(report,'$.status','unknown',
            '$.gap','worker restarted','$.release_confirmed',json('false')) WHERE active=1;",
        )?;
        Ok(Self {
            live: Mutex::default(),
            serial: AtomicU64::new(0),
        })
    }
}
impl Session {
    fn interrupt(&self, why: &'static str) {
        let mut p = self.data.lock().unwrap();
        if p.requested.is_none() {
            p.requested = Some(why);
            self.quit.store(true, Ordering::Release);
            p.report["status"] = "stopping".into();
            self.wake.notify_all();
        }
    }
}

impl Host {
    pub(super) fn revoke(&self, f: &Value) -> Result<()> {
        let id = field(f, "operation_id")?;
        let generation = positive(f, "controller_generation")?;
        let live = self.controls.live.lock().unwrap();
        if let Some(s) = live.get(id) {
            if s.data.lock().unwrap().grant["controller_generation"] == generation {
                s.interrupt("revoked");
            }
        } else {
            // A revoke may race the start dispatch thread. Fence first.
            let result = json!({"operation_id":id,"status":"revoked","controller_generation":generation,
                "release_confirmed":false,"steps":0});
            self.db.lock().unwrap().execute(
                "INSERT OR IGNORE INTO operations VALUES(?,'','','',0,?)",
                params![id, result.to_string()],
            )?;
        }
        Ok(())
    }
    pub(super) fn control(self: &Arc<Self>, f: &Value) -> Result<Value> {
        let a = &f["input"];
        let id = field(a, "operation_id")?;
        let actor = field(&f["context"], "access_identity")?;
        let name = field(f, "handler")?;
        let g = &f["context"]["execution_grant"];
        ensure!(
            id.len() <= 128 && g["operation_id"] == id,
            "missing host execution grant"
        );
        let generation = positive(g, "controller_generation")?;
        let mut live = self.controls.live.lock().unwrap();
        let old: Option<(String, String, String)> = self
            .db
            .lock()
            .unwrap()
            .query_row(
                "SELECT actor,signature,report FROM operations WHERE id=?",
                [id],
                |r| Ok((r.get(0)?, r.get(1)?, r.get(2)?)),
            )
            .optional()?;
        let signature = digest(a);
        if let Some((owner, sig, stored)) = old {
            ensure!(owner == actor || owner.is_empty(), "operation unavailable");
            let report: Value = serde_json::from_str(&stored)?;
            ensure!(
                report["controller_generation"] == generation,
                "operation generation changed"
            );
            if name == "start_program" {
                ensure!(
                    sig == signature,
                    "operation conflict or stopped before start"
                )
            }
            let Some(session) = live.get(id).cloned() else {
                ensure!(name != "update_program", "operation has ended");
                return progress(report.clone(), a, &report["rounds"]);
            };
            drop(live);
            if name == "stop_program" {
                session.interrupt("stopped");
                // Allow the device to acknowledge before the host closes the route.
                let p = session.data.lock().unwrap();
                let (p, _) = session
                    .wake
                    .wait_timeout_while(p, Duration::from_millis(800), |p| {
                        p.report["status"] == "stopping"
                    })
                    .unwrap();
                return Ok(p.report.clone());
            }
            let mut p = session.data.lock().unwrap();
            if name == "update_program" {
                if p.report["interaction_guard"] == selection::NAME {
                    selection::validate_intent(&a["intent"], p.report["read_only"] == true)?;
                }
                let key = field(a, "request_id")?;
                ensure!(key.len() <= 128, "request id too long");
                if let Some(sig) = p.updates.get(key) {
                    ensure!(*sig == signature, "request conflict");
                    return Ok(p.report.clone());
                }
                let prev = positive(&p.grant, "intent_revision")?;
                let mut next = p.grant.clone();
                next["intent_revision"] = (prev + 1).into();
                ensure!(
                    p.requested.is_none()
                        && p.updates.len() < 1024
                        && a["intent"].is_object()
                        && a["intent"].to_string().len() <= 8192
                        && next == *g
                        && a["expected_intent_revision"] == prev
                        && a["intent_revision"] == prev + 1
                        && millis() < positive(g, "expires_at_ms")?,
                    "intent revision, limits or grant changed"
                );
                p.grant = next;
                p.intent = a["intent"].clone();
                p.report["intent_revision"] = (prev + 1).into();
                p.report["summary"] = Value::Null;
                selection::reset(&mut p.report);
                p.report["intent_requested_at_ms"] = millis().into();
                p.updates.insert(key.to_owned(), signature);
                session.wake.notify_all();
            }
            return progress(p.report.clone(), a, &report["rounds"]);
        }
        if name == "stop_program" {
            let report = json!({"operation_id":id,"status":"stopped","steps":0,"release_confirmed":false,
                              "controller_generation":generation,"gap":"stopped before dispatch"});
            self.db.lock().unwrap().execute(
                "INSERT INTO operations VALUES(?,?,'','',0,?)",
                params![id, actor, report.to_string()],
            )?;
            return Ok(report);
        }
        ensure!(
            name == "start_program" && live.len() < 8,
            "operation unavailable or controller busy"
        );
        let program = field(a, "program_id")?;
        let revision = field(a, "revision")?;
        let surface = field(a, "surface_id")?;
        let until = positive(g, "expires_at_ms")?;
        let admitted = Instant::now();
        let left = until.saturating_sub(millis());
        let interval = a
            .get("interval_ms")
            .map(|_| positive(a, "interval_ms"))
            .transpose()?
            .unwrap_or(60);
        let read_only = match a.get("read_only") {
            None => false,
            Some(v) => v.as_bool().context("invalid read_only")?,
        };
        let guarded = a.get("interaction_guard").is_some();
        if guarded {
            ensure!(
                a["interaction_guard"] == selection::NAME && surface == "sandbox-desktop",
                "unsupported interaction guard"
            );
            selection::validate_intent(&a["intent"], read_only)?;
        }
        let max_steps = positive(g, "max_steps")?;
        let max_observations = positive(g, "max_observations")?;
        ensure!(
            g["program_id"] == program
                && g["revision"] == revision
                && g["surface_id"] == surface
                && g["intent_revision"] == 1
                && a["intent_revision"] == 1
                && (1..=86400000).contains(&left)
                && (10..=1000).contains(&interval)
                && max_steps <= 1_000_000
                && max_observations <= 1_000_000
                && (read_only || g["read_only"] != true)
                && positive(g, "max_duration_ms")? <= 1000
                && a["input"].is_object()
                && a["intent"].is_object()
                && a["intent"].to_string().len() <= 8192
                && a["input"].to_string().len() <= 65536,
            "invalid start, grant or budget"
        );
        // Publication can wait for a host round trip. Never let it block
        // revoke processing while we own the live session map.
        let _admission = self
            .registration
            .try_lock()
            .map_err(|_| anyhow::anyhow!("registration busy"))?;
        let doc = self.program(program, Some(revision), true)?;
        validate(&doc["schema"]["input"], &a["input"])?;
        let service = field(g, "instance_ref")?;
        let mut source = None;
        for action in [
            "capture_surface",
            "stop_input",
            "get_input_state",
            "input_step",
        ] {
            if read_only && action == "input_step" {
                continue;
            }
            let dep = &doc["dependencies"][action];
            let target = &dep["expected_source"];
            let pair = (field(target, "channel")?, field(target, "app")?);
            ensure!(
                has(&g["actions"], action)
                    && dep["action"] == action
                    && dep["instance_ref"] == service
                    && self.grants[program][action] == *dep
                    && target["action"] == action
                    && source.is_none_or(|p| p == pair),
                "invalid device dependency: {action}"
            );
            source = Some(pair);
        }
        let mut report = json!({"operation_id":id,"program_id":program,"revision":revision,"surface_id":surface,
            "controller_generation":generation,"intent_revision":1,"effective_intent_revision":0,
            "max_observations":max_observations,"max_steps":max_steps,
            "status":"running","read_only":read_only,"expires_at_ms":until,"steps":0,"rounds":0,
            "release_confirmed":false,"fenced":false,"started_at_ms":millis(),"reports_dropped":0,
            "instance_ref":service,"source":doc["dependencies"]["capture_surface"]["expected_source"]});
        if guarded {
            report["interaction_guard"] = selection::NAME.into();
            selection::reset(&mut report);
        }
        self.db.lock().unwrap().execute(
            "INSERT INTO operations VALUES(?,?,?,?,1,?)",
            params![id, actor, signature, program, report.to_string()],
        )?;
        let session = Arc::new(Session {
            data: Mutex::new(Progress {
                grant: g.clone(),
                intent: a["intent"].clone(),
                report: report.clone(),
                requested: None,
                updates: HashMap::new(),
            }),
            quit: Arc::default(),
            wake: Condvar::new(),
        });
        live.insert(id.to_owned(), session.clone());
        let host = self.clone();
        let task = Task {
            host,
            session,
            doc,
            input: a["input"].clone(),
            interval: Duration::from_millis(interval),
            deadline: admitted + Duration::from_millis(left),
            read_only,
            guarded,
            max_steps,
            max_observations,
        };
        std::thread::spawn(move || task.run());
        Ok(report)
    }
}

struct Task {
    host: Arc<Host>,
    session: Arc<Session>,
    doc: Value,
    input: Value,
    interval: Duration,
    deadline: Instant,
    read_only: bool,
    guarded: bool,
    max_steps: u64,
    max_observations: u64,
}

impl Task {
    // Only an explicit pre-dispatch refusal permits discarding the old
    // proposal. Never repeat an input whose outcome is unknown.
    fn superseded(&self, grant: &Value, error: &anyhow::Error) -> bool {
        if !error
            .downcast_ref::<Refusal>()
            .is_some_and(|r| r.0["code"] == "INTENT_SUPERSEDED")
        {
            return false;
        }
        let s = &self.session;
        let (p, _) = s
            .wake
            .wait_timeout_while(s.data.lock().unwrap(), Duration::from_millis(100), |p| {
                p.requested.is_none() && p.grant["intent_revision"] == grant["intent_revision"]
            })
            .unwrap();
        p.grant["intent_revision"] != grant["intent_revision"]
    }
    fn device(&self, g: &Value, action: &str, mut args: Value) -> Result<Value> {
        let dep = &self.doc["dependencies"][action];
        for k in [
            "operation_id",
            "surface_id",
            "controller_generation",
            "intent_revision",
        ] {
            args[k] = g[k].clone()
        }
        if let Some(schema) = dep.get("input_schema") {
            validate(schema, &args)?
        }
        let serial = self.host.controls.serial.fetch_add(1, Ordering::Relaxed);
        let packet = json!({"type":"request","target":"instance","operation_id":g["operation_id"],
            "controller_generation":g["controller_generation"],"call_id":format!("control-{serial}"),
            "input":args,"instance_ref":dep["instance_ref"],"action":dep["action"],"expected_source":dep["expected_source"]});
        let safety = matches!(action, "stop_input" | "get_input_state");
        let not_cancelled = AtomicBool::new(false);
        let token = if safety {
            &not_cancelled
        } else {
            self.session.quit.as_ref()
        };
        let mut until = Instant::now() + Duration::from_millis(300);
        if !safety {
            until = until.min(self.deadline)
        }
        ensure!(Instant::now() < until, "deadline");
        let r = self.host.request_until(packet, token, until)?;
        ensure!(
            r.is_object()
                && r.get("error").is_none()
                && r["controller_generation"] == g["controller_generation"],
            "bad device reply"
        );
        if let Some(schema) = dep.get("output_schema") {
            validate(schema, &r)?
        }
        Ok(r)
    }

    fn run(self) {
        let s = &self.session;
        let (tx, rx) = mpsc::sync_channel::<Value>(8);
        let host = self.host.clone();
        std::thread::spawn(move || {
            for summary in rx {
                let _ = host.db.lock().unwrap().execute(
                    "UPDATE operations SET report=? WHERE id=? AND active=1",
                    params![summary.to_string(), summary["operation_id"].as_str()],
                );
            }
        });
        let outcome = self.drive(&tx);
        drop(tx);
        let (g, status) = {
            let mut p = s.data.lock().unwrap();
            let status = p.requested.unwrap_or_else(|| {
                if self.expired(&p.grant) {
                    "expired"
                } else if let Ok(why) = outcome.as_ref() {
                    why
                } else {
                    "failed"
                }
            });
            if status == "failed" {
                selection::reset(&mut p.report);
                p.report["gap"] = "invalid observation, proposal or missing device receipt".into()
            }
            p.requested = Some(status);
            p.report["status"] = "stopping".into();
            (p.grant.clone(), status)
        };
        let ack = self
            .device(&g, "stop_input", json!({}))
            .or_else(|_| self.device(&g, "get_input_state", json!({})));
        // Completion reports are terminal. An older asynchronous snapshot must
        // never overwrite this row after the operation is closed.
        let mut live = self.host.controls.live.lock().unwrap();
        let mut p = s.data.lock().unwrap();
        p.report["status"] = status.into();
        p.report["ended_at_ms"] = millis().into();
        if let Ok(a) = ack
            && a["operation_id"] == g["operation_id"]
            && a["controller_generation"] == g["controller_generation"]
            && a["step_seq"].as_u64().is_some_and(|n| n <= self.max_steps)
            && a["fenced"] == true
        {
            p.report["fenced"] = true.into();
            p.report["release_confirmed"] = (a["release_confirmed"] == true).into();
            p.report["device_steps"] = a["step_seq"].clone();
            if a["held_at_stop"].is_boolean() {
                p.report["held_at_stop"] = a["held_at_stop"].clone();
            }
            for k in [
                "released_at_ms",
                "sent_at_ms",
                "moves",
                "clicks",
                "key_steps",
                "frame_age_ms",
                "frame_age_us",
                "stop_received_at_us",
                "release_latency_ns",
                "observations",
            ] {
                if a[k].is_u64() {
                    p.report[k] = a[k].clone();
                }
            }
            if let Some(reason) = a["reason"].as_str() {
                p.report["device_reason"] = json!(reason);
                // A split channel can fence an in-flight observation on the
                // device before the controller receives its revoke frame.
                // Only a verified terminal receipt can resolve that race.
                if status == "failed" && reason == "revoked" && a["release_confirmed"] == true {
                    p.report["status"] = json!("revoked");
                    p.report["gap"] = json!("device revoked during dispatch");
                }
                if matches!(reason, "blur" | "takeover") {
                    p.report["status"] = json!("interrupted");
                    p.report["gap"] = json!("device focus or control lost");
                }
            }
        } else {
            p.report["release_confirmed"] = false.into();
            p.report["gap"] = "device release unconfirmed".into();
        }
        let id = g["operation_id"].as_str().unwrap();
        if self
            .host
            .db
            .lock()
            .unwrap()
            .execute(
                "UPDATE operations SET active=0,report=? WHERE id=?",
                params![p.report.to_string(), id],
            )
            .is_ok()
        {
            live.remove(id);
        }
        s.wake.notify_all();
    }
    fn remaining(&self, g: &Value) -> Duration {
        let wall = g["expires_at_ms"]
            .as_u64()
            .unwrap_or_default()
            .saturating_sub(millis());
        self.deadline
            .saturating_duration_since(Instant::now())
            .min(Duration::from_millis(wall))
    }
    fn expired(&self, g: &Value) -> bool {
        self.remaining(g).is_zero()
    }

    fn drive(&self, tx: &mpsc::SyncSender<Value>) -> Result<&'static str> {
        let s = &self.session;
        let mut selection = self.guarded.then(selection::Selection::default);
        let mut state = json!({});
        let mut receipt = Value::Null;
        let mut steps = 0;
        let mut rounds = 0;
        let mut previous_intent = Value::Null;
        let mut previous_layout = Value::Null;
        let mut frame_seq = 0;
        let mut requested_frames = 0;
        loop {
            let (g, intent) = {
                let p = s.data.lock().unwrap();
                if let Some(reason) = p.requested {
                    return Ok(reason);
                }
                (p.grant.clone(), p.intent.clone())
            };
            if self.expired(&g) {
                return Ok("expired");
            }
            if previous_intent != g["intent_revision"] {
                state = json!({});
                receipt = Value::Null;
                previous_intent = g["intent_revision"].clone();
            }
            if requested_frames >= self.max_observations {
                return Ok("observation_budget_exhausted");
            }
            requested_frames += 1;
            let sent = Instant::now();
            let observation = self.device(&g, "capture_surface", json!({}));
            if observation
                .as_ref()
                .is_err_and(|error| self.superseded(&g, error))
            {
                continue;
            }
            let round_trip = sent.elapsed();
            {
                let mut p = s.data.lock().unwrap();
                if p.grant["intent_revision"] != g["intent_revision"] {
                    continue;
                }
                if let Ok(obs) = &observation {
                    ensure!(
                        obs["intent_revision"] == g["intent_revision"]
                            && obs["controller_generation"] == g["controller_generation"]
                            && obs["surface_id"] == g["surface_id"]
                            && obs["samples"].is_array()
                            && obs["layout_rev"].is_u64()
                            && obs["observed_after_step"] == steps
                            && positive(obs, "frame_seq")? > frame_seq
                            && (self.read_only || obs["focused"] == true),
                        "invalid observation"
                    );
                    field(obs, "frame_ref")?;
                    frame_seq = positive(obs, "frame_seq")?;
                    if previous_layout != obs["layout_rev"] {
                        state = json!({});
                        receipt = Value::Null;
                        p.report["summary"] = Value::Null;
                        selection::reset(&mut p.report);
                        previous_layout = obs["layout_rev"].clone();
                    }
                    p.report["frame_seq"] = frame_seq.into();
                    p.report["layout_rev"] = previous_layout.clone();
                    p.report["observed_after_step"] = obs["observed_after_step"].clone();
                    if p.report["effective_intent_revision"] != g["intent_revision"] {
                        p.report["effective_intent_revision"] = g["intent_revision"].clone();
                        p.report["intent_effective_at_ms"] = millis().into();
                    }
                    p.report["frame_ref"] = obs["frame_ref"].clone();
                    p.report["captured_at_ms"] = obs["captured_at_ms"].clone();
                }
            }
            let obs = observation?;
            let input = json!({"observation":obs,"settings":self.input,"intent":intent,"state":state,
                "receipt":receipt,"step_seq":steps+1});
            let decision = sandbox::execute(
                field(&self.doc, "code")?,
                &input,
                sandbox::Execution {
                    cancelled: s.quit.clone(),
                    tools: vec![],
                    call: Arc::new(|_, _, _| bail!("controller has no raw tools")),
                },
            )?;
            validate(&self.doc["schema"]["output"], &decision)?;
            ensure!(
                decision.is_object() && decision.to_string().len() <= 8192,
                "invalid proposal"
            );
            state = decision.get("state").cloned().unwrap_or_else(|| json!({}));
            rounds += 1;
            let done = decision["done"] == true;
            {
                let p = s.data.lock().unwrap();
                if let Some(reason) = p.requested {
                    return Ok(reason);
                }
                if p.grant["intent_revision"] != g["intent_revision"] {
                    continue;
                }
            }
            if self.expired(&g) {
                return Ok("expired");
            }
            let step = propose(&decision, &g)?;
            let feedback = selection
                .as_mut()
                .map(|guard| guard.check(&intent, &obs, step.as_ref(), done))
                .transpose()?;
            if let Some(mut step) = step {
                ensure!(!self.read_only, "input requires control");
                let ms = positive(&step, "duration_ms")?;
                if steps >= self.max_steps {
                    return Ok("budget_exhausted");
                }
                // Leave at least one observation for checking the actual effect.
                if requested_frames >= self.max_observations {
                    return Ok("observation_budget_exhausted");
                }
                // A fast capture doesn't bound the next command's transport.
                // Keep at least one scheduling interval for delivery and
                // confirmation, in addition to the entire requested hold.
                let hold = Duration::from_millis(ms);
                if self.remaining(&g) <= hold + round_trip.max(self.interval) {
                    return Ok("expired");
                }
                step["step_seq"] = (steps + 1).into();
                step["frame_ref"] = obs["frame_ref"].clone();
                step["layout_rev"] = obs["layout_rev"].clone();
                let r = match self.device(&g, "input_step", step) {
                    Ok(receipt) => receipt,
                    Err(error) if self.superseded(&g, &error) => continue,
                    // Delivery can still race the device's clock. Only an
                    // explicit refusal backed by our own clock is definitive.
                    // Never retry or count that step. Release is checked below
                    // using the same independent stop/get receipts as usual.
                    Err(error)
                        if error.downcast_ref::<Refusal>().is_some_and(|r| {
                            r.0["code"] == "CONTROL_DENIED"
                                && r.0["message"] == "insufficient time for input"
                                && self.remaining(&g) <= hold
                        }) =>
                    {
                        return Ok("expired");
                    }
                    Err(error) => return Err(error),
                };
                ensure!(
                    r["operation_id"] == g["operation_id"]
                        && r["controller_generation"] == g["controller_generation"]
                        && r["fenced"] == false
                        && r["step_seq"] == steps + 1
                        && r["intent_revision"] == g["intent_revision"],
                    "uncertain input"
                );
                steps += 1;
                receipt = r;
            }
            let mut p = s.data.lock().unwrap();
            p.report["steps"] = steps.into();
            p.report["rounds"] = rounds.into();
            if receipt["frame_age_ms"].is_u64() {
                p.report["frame_age_ms"] = receipt["frame_age_ms"].clone();
            }
            if p.grant["intent_revision"] != g["intent_revision"] {
                continue;
            }
            if let Some(ref checked) = feedback {
                p.report["summary"] = checked.summary.into();
                p.report["selection_verified"] = checked.verified.into();
            } else if let Some(text) = decision["summary"].as_str() {
                p.report["summary"] = text.chars().take(240).collect::<String>().into();
            }
            if tx.try_send(p.report.clone()).is_err() {
                p.report["reports_dropped"] =
                    (p.report["reports_dropped"].as_u64().unwrap_or(0) + 1).into();
            }
            if let Some(terminal) = feedback.and_then(|checked| checked.terminal) {
                return Ok(terminal);
            }
            if done {
                return Ok("completed");
            }
            if requested_frames >= self.max_observations {
                return Ok("observation_budget_exhausted");
            }
            if p.requested.is_some() {
                return Ok("stopped");
            }
            let wait = self
                .interval
                .min(self.deadline.saturating_duration_since(Instant::now()));
            drop(s.wake.wait_timeout(p, wait).unwrap());
        }
    }
}
