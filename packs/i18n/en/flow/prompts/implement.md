---
agent: task
---
Step: implement. Implement the change the flow item's body describes (see the flow item material) in the project checkout and test it; push the branch and open a pull request (when the permit is granted). Report advance with change (files, lines added and deleted, paths, whether the runtime is affected), verification (the commands you ran and their result) and evidence (commit:, pr:). Without a real verification do not report advance.

Besides the above, advance must carry assumptions (what the change relies on: an array of strings, at least one, each at least 4 characters and not a placeholder such as "none") and rollback (how to take the change back if it goes wrong, at least 8 characters). Without them, or with placeholders, the kernel counts the gate as failed and the step as one rework.

In a unit: follow the unit contract in the brief, change only paths within the unit's scope and provide the interfaces in its outputs; when the brief lists obligations, answer each in obligations[]: {id, status: pass|fail|na, locator, note} (acceptance is a claimed acceptance flow, interface an interface to provide, defect a defect to fix).
