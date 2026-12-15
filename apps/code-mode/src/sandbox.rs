use anyhow::{Result, ensure};
use mlua::{ChunkMode, HookTriggers, Lua, LuaOptions, LuaSerdeExt, StdLib, Table, VmState};
use serde_json::{Value, json};
use std::{
    sync::{
        Arc,
        atomic::{AtomicBool, AtomicUsize, Ordering},
    },
    time::{Duration, Instant},
};

pub type Call = Arc<dyn Fn(usize, String, Value) -> Result<Value> + Send + Sync>;
pub struct Execution {
    pub call: Call,
    pub cancelled: Arc<AtomicBool>,
    pub tools: Vec<Value>,
}

fn arguments(lua: &Lua, t: Option<Table>) -> mlua::Result<Value> {
    let args = match t {
        Some(t) => lua.from_value::<Value>(mlua::Value::Table(t))?,
        None => json!({}),
    };
    if !args.is_object() {
        return Err(mlua::Error::runtime("tool arguments must be an object"));
    }
    Ok(args)
}
fn vm() -> mlua::Result<Lua> {
    let lua = Lua::new_with(
        StdLib::TABLE | StdLib::STRING | StdLib::MATH | StdLib::UTF8,
        LuaOptions::default(),
    )?;
    lua.set_memory_limit(8 << 20)?;
    Ok(lua)
}
pub fn validate(code: &str) -> Result<()> {
    ensure!(code.len() <= 65536, "source too large");
    vm()?.load(code).set_mode(ChunkMode::Text).into_function()?;
    Ok(())
}
pub fn execute(code: &str, input: &Value, run: Execution) -> Result<Value> {
    ensure!(code.len() <= 65536, "source too large");
    let lua = vm()?;
    let done = run.cancelled.clone();
    let fuel = AtomicUsize::new(0);
    let until = Instant::now() + Duration::from_secs(90);
    lua.set_hook(
        HookTriggers::new().every_nth_instruction(1000),
        move |_, _| {
            if done.load(Ordering::Acquire)
                || Instant::now() > until
                || fuel.fetch_add(1, Ordering::Relaxed) >= 2000
            {
                return Err(mlua::Error::runtime(
                    "program cancelled or execution limit exceeded",
                ));
            }
            Ok(VmState::Continue)
        },
    )?;
    let env = lua.create_table()?;
    for key in [
        "ipairs", "pairs", "next", "select", "tonumber", "tostring", "type", "assert", "error",
        "math", "table", "string", "utf8",
    ] {
        env.set(key, lua.globals().get::<mlua::Value>(key)?)?;
    }
    env.set("input", lua.to_value(input)?)?;
    let tools = lua.create_table()?;
    let count = Arc::new(AtomicUsize::new(0));
    let single = count.clone();
    let caller = run.call.clone();
    let cancelled = run.cancelled.clone();
    tools.set(
        "call",
        lua.create_function(move |lua, (id, t): (String, Option<Table>)| {
            let n = single.fetch_add(1, Ordering::Relaxed);
            if n >= 64 || cancelled.load(Ordering::Acquire) || Instant::now() > until {
                return Err(mlua::Error::runtime("tool budget exhausted"));
            }
            let output = caller(n, id, arguments(lua, t)?).map_err(mlua::Error::external)?;
            lua.to_value(&output)
        })?,
    )?;
    let cancelled = run.cancelled.clone();
    let caller = run.call;
    tools.set(
        "parallel",
        lua.create_function(move |lua, (list, rest): (Table, mlua::MultiValue)| {
            // Lua silently ignores extra positional arguments and sequence_values
            // stops at the first hole. Validate the entire batch before dispatch.
            let invalid = || {
                mlua::Error::runtime(
                    "tools.parallel expects one non-empty array of {id, args} entries",
                )
            };
            let len = list.raw_len();
            if !rest.is_empty() || len == 0 {
                return Err(invalid());
            }
            if len > 16 {
                return Err(mlua::Error::runtime("parallel call limit"));
            }
            for key in list.clone().pairs::<mlua::Value, mlua::Value>() {
                if !matches!(key?.0, mlua::Value::Integer(n) if (1..=len as i64).contains(&n)) {
                    return Err(invalid());
                }
            }
            let mut batch = Vec::new();
            for index in 1..=len {
                let item: Table = list.raw_get(index).map_err(|_| invalid())?;
                let n = count.fetch_add(1, Ordering::Relaxed);
                if n >= 64 || cancelled.load(Ordering::Acquire) || Instant::now() > until {
                    return Err(mlua::Error::runtime("parallel call limit"));
                }
                batch.push((
                    n,
                    item.get::<String>("id")?,
                    arguments(lua, item.get("args")?)?,
                ));
            }
            let results = std::thread::scope(|scope| {
                let workers = batch
                    .into_iter()
                    .map(|(n, id, args)| {
                        let call = caller.clone();
                        scope.spawn(move || call(n, id, args))
                    })
                    .collect::<Vec<_>>();
                workers
                    .into_iter()
                    .map(|w| match w.join() {
                        Ok(Ok(v)) => v,
                        Ok(Err(e)) => json!({"error":e.to_string()}),
                        Err(_) => json!({"error":"child interrupted"}),
                    })
                    .collect::<Vec<_>>()
            });
            lua.to_value(&results)
        })?,
    )?;
    let directory = run.tools;
    let candidates = directory.clone();
    tools.set(
        "search",
        lua.create_function(move |lua, query: String| {
            let q = query.to_lowercase();
            let found = candidates
                .iter()
                .filter(|t| t.to_string().to_lowercase().contains(&q))
                .take(30)
                .collect::<Vec<_>>();
            lua.to_value(&found)
        })?,
    )?;
    tools.set(
        "describe",
        lua.create_function(move |lua, id: String| {
            match directory.iter().find(|t| t["name"] == id || t["id"] == id) {
                Some(tool) => lua.to_value(tool),
                None => Ok(mlua::Value::Nil),
            }
        })?,
    )?;
    env.set("tools", tools)?;
    env.set("wait_for", lua.create_function(|_, x: mlua::Value| Ok(x))?)?;
    let out = lua
        .load(code)
        .set_mode(ChunkMode::Text)
        .set_environment(env)
        .eval::<mlua::Value>()?;
    ensure!(
        !run.cancelled.load(Ordering::Acquire) && Instant::now() <= until,
        "program cancelled or expired"
    );
    let result: Value = lua.from_value(out)?;
    ensure!(
        serde_json::to_vec(&result)?.len() <= 900_000,
        "output too large"
    );
    Ok(result)
}

#[cfg(test)]
mod tests {
    use super::*;
    fn fixture() -> Execution {
        Execution {
            tools: vec![json!({"id":"read"})],
            cancelled: Arc::default(),
            call: Arc::new(|n, name, args| Ok(json!([n, name, args]))),
        }
    }
    #[test]
    fn restricted_and_bounded() {
        for code in [
            "return os.execute('x')",
            "return require('io')",
            "return debug.traceback()",
            "while true do end",
            "return string.rep('x',9000000)",
            "return load('return true')()",
        ] {
            assert!(execute(code, &json!({}), fixture()).is_err(), "{code}");
        }
    }
    #[test]
    fn parallel_rejects_invalid_batches_before_any_child_call() {
        for code in [
            "return tools.parallel({id='x'}, {id='y'})",
            "return tools.parallel({id='x'})",
            "return tools.parallel({{id='x'}}, {id='y'})",
            "return tools.parallel({{id='x'}, [3]={id='y'}})",
            "return tools.parallel({{id='x'}, other={id='y'}})",
        ] {
            let mut exec = fixture();
            exec.call = Arc::new(|_, _, _| panic!("invalid batch dispatched"));
            let err = execute(code, &json!({}), exec).unwrap_err();
            assert!(err.to_string().contains("tools.parallel expects"), "{err}");
        }
    }
    #[test]
    fn ordered_parallel() -> Result<()> {
        let out = execute(
            "return tools.parallel({{id='x',args={path=input.name}},{id='y'}})",
            &json!({"name":"一"}),
            fixture(),
        )?;
        assert_eq!(out, json!([[0,"x",{"path":"一"}],[1,"y",{}]]));
        Ok(())
    }
}
