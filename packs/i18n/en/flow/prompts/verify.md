---
agent: task
---
Step: verify. Test this unit's change in the checkout (build, tests, each acceptance criterion). Report advance with verification when it passes; report again with the failures as findings (blockers with evidence) when it does not. When a deterministic executor does this step, this brief is an audit record only.

Write each check in verification as `<check>=pass@<commit>`, separated by `; `; <commit> is the commit you verified (the pushed head of this unit's branch), 7 to 40 lowercase hexadecimal characters only; the merge compares it with the branch head and stops when the branch moved after the check (head_moved). When the brief's focus materials include a verify_guide (the project's verification guide), read it in full first and verify the way it says; without one, follow this brief.
