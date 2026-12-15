//! Optional policy for computer-use's synthetic button. It never interprets
//! an arbitrary controller's intent or accepts a Lua summary as evidence.
use super::*;

pub(super) const NAME: &str = "sandbox-selection";

pub(super) fn validate_intent(intent: &Value, read_only: bool) -> Result<()> {
    let watch = intent["watch"].as_bool().context("watch must be boolean")?;
    let finish = intent["finish"]
        .as_bool()
        .context("finish must be boolean")?;
    ensure!(
        !(watch && finish) && (!read_only || watch),
        "invalid selection intent"
    );
    Ok(())
}

#[derive(Default)]
pub(super) struct Selection {
    last_click: Option<(u64, u64)>,
    once_used: bool,
}

pub(super) struct Feedback {
    pub summary: &'static str,
    pub verified: bool,
    pub terminal: Option<&'static str>,
}

impl Selection {
    pub fn check(
        &mut self,
        intent: &Value,
        obs: &Value,
        step: Option<&Value>,
        done: bool,
    ) -> Result<Feedback> {
        let layout = obs["layout_rev"].as_u64().context("layout")?;
        let after = obs["observed_after_step"].as_u64().context("step")?;
        // The 7x4 indicator may have one pixel covered by the pointer.
        let pixels = &obs["samples"];
        let visible = (3..7)
            .flat_map(|y| (3..10).map(move |x| (y, x)))
            .filter(|&(y, x)| pixels[y][x] == 158)
            .count()
            >= 27;
        let watch = intent["watch"] == true;
        let once = intent["finish"] == true;
        let verified = visible && self.last_click == Some((layout, after));
        ensure!(!done || (once && visible), "unconfirmed completion");
        let summary = if watch {
            ensure!(step.is_none(), "observation cannot send input");
            if visible {
                "visible selection"
            } else {
                "observing"
            }
        } else if visible {
            ensure!(step.is_none(), "button already selected");
            if verified {
                "selected"
            } else {
                "visible selection"
            }
        } else {
            // A new intent revision or layout cannot renew a spent click.
            ensure!(!once || !self.once_used, "single click unconfirmed");
            if let Some(input) = step {
                ensure!(input.get("keys").is_none(), "pointer only");
                if let Some(button) = input.get("click") {
                    ensure!(button == "left", "left click only");
                    self.last_click = Some((layout, after + 1));
                    self.once_used |= once;
                    "checking"
                } else {
                    "approaching"
                }
            } else {
                "observing"
            }
        };
        // An existing highlight is real but cannot be attributed to this run.
        let terminal = (once && visible).then_some(if verified {
            "completed"
        } else {
            "already_selected"
        });
        Ok(Feedback {
            summary,
            verified,
            terminal,
        })
    }
}

pub(super) fn reset(report: &mut Value) {
    if report["interaction_guard"] == NAME {
        report["selection_verified"] = false.into();
        report["summary"] = Value::Null;
    }
}
