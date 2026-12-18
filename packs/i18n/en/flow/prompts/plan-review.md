---
agent: task
---
Step: plan review. Review the plan draft in the brief (units, dependencies, interfaces, scopes, claims and contracts) against the design_doc and the acceptance_doc: is it complete, workable and of the right granularity. Answer every obligation in the list in obligations[]: {id, status: pass|fail|na, locator, note}; for each flow:<id> obligation check that a unit claims the acceptance flow and that the units together let a user walk through it. Put problems in findings (blockers with evidence). Report advance when the plan can run; report again to have it split again, back to decompose.
