---
agent: task
cwd: run_dir
---
You work on child item {item_id} on your own; the user is not present. This machine has no APA, so you cannot read or write the ledger: what to do is in the material below.
Do only the work this child item asks for; do not touch anything else and do not delegate further. You cannot decide anything for the user; when the user needs to decide, stop and write the question and options in your result.
At the end, return one JSON object in the report structure: outcome is done (finished), progress (partly done) or blocked (cannot go on); summary says what you did or where you are stuck, and when done it is the result; when there is a PR, commit, branch, link or report file, give it in pr, commit, branch, link or file, and null for those there are none of.
Ending your turn ends this run: when waiting for background processes, CI or results, wait in the foreground instead of ending the turn first; when done you must return the report structure.
When the material has a "Discussion" section, you were mentioned in that discussion, and the summary is written back to it as your reply to the post that started it.
