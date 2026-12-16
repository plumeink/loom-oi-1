use anyhow::Result;
use serde_json::{Value, json};
use std::io::{BufRead, BufReader, Write};
use std::process::{Child, ChildStdout, Command, Stdio};
use tempfile::TempDir;

struct Worker(Child, BufReader<ChildStdout>);
impl Drop for Worker {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}
impl Worker {
    fn start(state: &TempDir) -> Result<Self> {
        Self::with_config(json!({"state_dir":state.path()}))
    }
    fn with_config(config: Value) -> Result<Self> {
        let mut p = Command::new(env!("CARGO_BIN_EXE_loom-code-mode"))
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()?;
        let r = BufReader::new(p.stdout.take().unwrap());
        let mut w = Worker(p, r);
        w.send(json!({"type":"start","protocol":1,"config":config}))?;
        assert_eq!(w.read()?["type"], "ready");
        Ok(w)
    }
    fn send(&mut self, f: Value) -> Result<()> {
        writeln!(self.0.stdin.as_mut().unwrap(), "{f}")?;
        Ok(())
    }
    fn read(&mut self) -> Result<Value> {
        let mut line = String::new();
        self.1.read_line(&mut line)?;
        Ok(serde_json::from_str(&line)?)
    }
    fn ask(&mut self, key: &str, name: &str, input: Value) -> Result<Value> {
        self.send(json!({"type":"invoke","handler":name,"input":input,"call_id":key,"context":{"access_identity":"author"}}))?;
        self.read()
    }
    fn ack(&mut self, f: &Value, result: Value) -> Result<()> {
        self.send(json!({"type":"result","call_id":f["call_id"],"result":result}))
    }
}

#[test]
fn personal_programs_require_a_working_revision_and_no_dependencies() -> Result<()> {
    let state = tempfile::tempdir()?;
    let mut w = Worker::with_config(json!({"state_dir":state.path(),"pure_library":true}))?;
    let code = "return {square=(input.x*input.x)/1}";
    let draft = json!({"id":"square","code":code,"description":"multiply"});
    for (key, name, args) in [
        ("temp", "execute", json!({"code":code})),
        ("device", "start_program", json!({})),
        (
            "external",
            "save_program",
            json!({"id":"square","code":code,"description":"x","dependencies":{"local":{}}}),
        ),
    ] {
        assert_eq!(w.ask(key, name, args)?["type"], "error");
    }
    let rev = w.ask("save", "save_program", draft)?["result"]["revision"].clone();
    assert!(rev.is_string());
    let pin = json!({"id":"square","revision":rev});
    let input = json!({"id":"square","revision":rev,"input":{"x":3}});
    assert_eq!(
        w.ask("missing", "test_program", input.clone())?["type"],
        "error"
    );
    assert_eq!(
        w.ask("oops", "publish_program", pin.clone())?["type"],
        "error"
    );
    let check = json!({"id":"square","revision":rev,"input":{"x":2},"expected":{"square":4}});
    assert_eq!(
        w.ask("pass", "test_program", check)?["result"]["passed"],
        true
    );
    let reg = w.ask("reg", "publish_program", pin)?;
    w.ack(&reg, json!({"registered":true,"published":false}))?;
    let activation = w.read()?;
    assert_eq!(activation["result"]["active"], true);
    assert_eq!(activation["result"]["scope"], "personal");
    assert_eq!(
        w.ask("run", "run_program", input.clone())?["result"]["result"]["square"],
        9.0
    );
    w.send(
        json!({"type":"invoke","handler":"run_program","call_id":"other","input":input,
        "context":{"access_identity":"somebody-else"}}),
    )?;
    assert_eq!(w.read()?["type"], "error");
    w.send(
        json!({"type":"invoke","handler":"square","call_id":"other-direct","input":{"x":3},
        "context":{"access_identity":"somebody-else","action_revision":rev}}),
    )?;
    assert_eq!(w.read()?["type"], "error");
    for (program, code) in [
        ("limited", "while true do end"),
        ("no_child", "return tools.call('read',input)"),
        ("no_file", "return {file=io.open('x')}"),
        ("no_loader", "return require('loader')"),
        ("typed", "return 3"),
    ] {
        let draft = json!({"id":program,"code":code,"description":"x"});
        let saved = w.ask(&format!("save-{program}"), "save_program", draft)?;
        let revision = &saved["result"]["revision"];
        assert!(revision.is_string());
        let args = json!({"id":program,"revision":revision,"input":{},"expected":{}});
        assert_eq!(w.ask(program, "test_program", args)?["type"], "error");
        let pin = json!({"id":program,"revision":revision});
        assert_eq!(
            w.ask(&format!("publish-{program}"), "publish_program", pin)?["type"],
            "error"
        );
    }
    Ok(())
}
fn draft(code: &str) -> Value {
    json!({"id":"pair","code":code,"description":"test","schema":{"input":{"type":"object"},"output":{}}})
}

#[test]
fn publication_is_confirmed_and_revision_pinned() -> Result<()> {
    let state = tempfile::tempdir()?;
    let mut w = Worker::start(&state)?;
    let v = draft("return tools.call('write',input)");
    let r1 = w.ask("first", "save_program", v.clone())?["result"]["revision"].clone();
    assert!(r1.is_string());
    assert_eq!(w.ask("conflict", "save_program", v)?["type"], "error");
    let failed = w.ask("fail", "test_program", json!({"id":"pair"}))?;
    assert_eq!(failed["type"], "error");
    let ok = w.ask(
        "mock",
        "test_program",
        json!({"id":"pair","mocks":{"write":5}}),
    )?;
    assert_eq!(ok["result"]["revision"], r1);
    assert_eq!(ok["result"]["children"][0]["status"], "mocked");
    let mut second = draft("return input.n+1");
    second["expected_revision"] = r1.clone();
    let r2 = w.ask("next", "save_program", second)?["result"]["revision"].clone();
    let register = w.ask("reg", "publish_program", json!({"id":"pair","revision":r2}))?;
    assert_eq!(register["actions"][0]["revision"], r2);
    w.send(json!({"type":"error","call_id":register["call_id"],"error":{"code":"UNSUPPORTED"}}))?;
    assert_eq!(w.read()?["type"], "error");
    assert_eq!(w.ask("no", "pair", json!({"n":2}))?["type"], "error");
    let frame = w.ask(
        "reg2",
        "publish_program",
        json!({"id":"pair","revision":r2}),
    )?;
    w.ack(&frame, json!({"registered":true,"published":false}))?;
    assert_eq!(w.read()?["result"]["revision"], r2);
    assert_eq!(w.ask("p", "pair", json!({"n":2}))?["result"], 3);
    let mut third = draft("return input.n+2");
    third["expected_revision"] = r2.clone();
    let r3 = w.ask("new", "save_program", third)?["result"]["revision"].clone();
    assert_eq!(w.ask("old", "pair", json!({"n":2}))?["result"], 3);
    drop(w);
    let mut w = Worker::start(&state)?;
    let restore = w.read()?;
    assert_eq!(restore["actions"][0]["revision"], r2);
    w.ack(&restore, json!({"registered":true}))?;
    let request = w.ask(
        "reg3",
        "publish_program",
        json!({"id":"pair","revision":r3}),
    )?;
    w.ack(&request, json!({"registered":true,"published":true}))?;
    assert_eq!(w.read()?["result"]["revision"], r3);
    assert_eq!(w.ask("p", "pair", json!({"n":2}))?["result"], 3);
    assert_eq!(w.ask("current", "pair", json!({"n":2}))?["result"], 4);
    assert_eq!(
        w.ask("pinned", "pair", json!({"n":2, "__program_revision":r3}))?["result"],
        4
    );
    assert_eq!(
        w.ask(
            "stale-handler",
            "pair",
            json!({"n":2, "__program_revision":r2})
        )?["type"],
        "error"
    );
    assert_eq!(w.ask("p", "pair", json!({"n":0}))?["type"], "error");
    let withdrawal = w.ask("off", "unpublish_program", json!({"id":"pair"}))?;
    assert_eq!(withdrawal["actions"], json!([]));
    w.ack(&withdrawal, json!({"registered":true}))?;
    assert_eq!(w.read()?["type"], "result");
    assert_eq!(w.ask("after", "pair", json!({"n":2}))?["type"], "error");
    Ok(())
}

#[test]
fn parallel_order_and_lost_write_never_rerun() -> Result<()> {
    let state = tempfile::tempdir()?;
    let mut worker = Worker::start(&state)?;
    let first=worker.ask("parent","execute",json!({"code":"assert(tools.describe('absent') == nil); return tools.parallel({{id='left'},{id='right'}})"}))?;
    let second = worker.read()?;
    let (left, right) = if first["action"] == "left" {
        (first, second)
    } else {
        (second, first)
    };
    assert_ne!(left["call_id"], right["call_id"]);
    assert_eq!(right["parent_call_id"], "parent");
    worker.ack(&right, json!("B"))?;
    worker.ack(&left, json!("A"))?;
    assert_eq!(worker.read()?["result"], json!(["A", "B"]));
    let input = json!({"code":"tools.call('write',{}); return tools.call('never',{})"});
    let write = worker.ask("uncertain", "execute", input.clone())?;
    assert_eq!(write["action"], "write");
    // Crash after the host has accepted a write, without a callback to the worker.
    drop(worker);
    let mut worker = Worker::start(&state)?;
    assert_eq!(
        worker.ask("uncertain", "execute", input.clone())?["type"],
        "error"
    );
    let log = worker.ask("audit", "list_executions", json!({}))?;
    assert_eq!(log["result"]["items"][0]["status"], "unknown");
    assert_eq!(
        log["result"]["items"][0]["children"][0]["request_id"],
        write["call_id"]
    );
    let request = worker.ask("stop", "execute", input.clone())?;
    assert_eq!(request["action"], "write");
    worker.send(json!({"type":"cancel","call_id":"stop"}))?;
    assert_eq!(worker.read()?["type"], "error");
    assert_eq!(worker.ask("stop", "execute", input)?["type"], "error");
    Ok(())
}
