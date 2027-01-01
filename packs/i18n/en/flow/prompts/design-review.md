---
agent: task
---
Step: design review. Read the design_doc in the brief (in full, the way the "Focus materials" part of the turn brief says); review the design, do not change it. Answer every obligation in the brief's list in obligations[] of the result: {id, status: pass|fail|na, locator, note}; pass needs a locator (<word>:<place>, for example section:compat), na needs a note of at least 8 characters. Put problems in the design in findings (blockers with evidence; keep the ids of the previous round). Report advance when there is no blocker and every obligation is answered; report again with a blocker with evidence, back to design.

Look for what is missing and stop over-design as well: a breach of the project guideline, an abstraction or layer without a reason, a copy of something that exists, old logic that should go but stays, and verification heavier than the risk are all findings. Look first for what can be removed or reused; more layers and mechanisms are not the default answer.
