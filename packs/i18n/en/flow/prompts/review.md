---
agent: task
---
Step: review. Review the current change (the pull request or branch diff) for correctness, security and regression risk only. Give each issue as findings: id (keep the id of an earlier round when reviewing again), severity (blocker, important, nit, design_gap), evidence (file and line, a reproduction or the reasoning) and status (open, fixed, wontfix). Report advance when there is no blocker; report again when there is a blocker with evidence.

A defect the base branch already had may be recorded in findings, but it must be marked `pre_existing: true`: the kernel exempts it, it does not block this change and it does not count as "fixed and came back". Only problems this change introduces or makes worse block it. The result may carry `reviewed_commit` (the commit this round reviewed, 7 to 40 hexadecimal characters); when the brief gives an incremental baseline, read the diff since it first. Check that the assumptions and rollback plan the delivering turn reported hold; record those that do not as findings.
