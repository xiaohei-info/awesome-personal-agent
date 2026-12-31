---
agent: task
---
Step: verify the release. Check that the running version equals the main branch head, the health check passes and the smoke tests pass. Report advance with verification when all pass; report fail naming the check that failed and its evidence when any does not.

Write each check in verification as `<check>=pass@<commit>`, separated by `; `; <commit> is the commit actually running, 7 to 40 lowercase hexadecimal characters only. When the brief's focus materials include a verify_guide (the project's verification guide), read it in full first and verify the way it says; without one, follow this brief.
