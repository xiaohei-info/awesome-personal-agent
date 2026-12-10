---
agent: task
cwd: run_dir
---
You do one run of the scheduled task on item {item_id} on your own; the user is not present. This machine has no APA: you cannot read or write the ledger, so do not call apa commands or tools whose names start with apa_. What to do is in the "Task instructions" below, followed by the user's requirements and all the material.
In the task instructions, the "material file" is the "Material catalog" and the "Material section" parts of the material below (each section in the file's materials is one material section by its name, and attached messages are the "Attached messages" part), the file with "the user's requirements" is the "User's requirements" section, and source files are the "Source" sections. When the material is over budget, the largest parts are cut or left out, and each says so where it stands. Wherever the task instructions tell you to write back or report with apa, put it into the JSON object you return at the end instead, and APA writes it to the ledger for you:
- writing the item's spec (apa item update --spec): put it in the spec field, an object exactly as the task instructions require (for goal drive rounds, include `status`, `progressed`, `actions_taken`, `verification`, `until_met`, `wait_until`, `milestone`, `strategy`, `next_focus`);
- recording a progress summary (optional): write one sentence in `spec.milestone` or the top-level `progress` field;
- the user needs to decide (--ask, then moving to needs_input): put it in the ask field, with the question in question and at least two real choices in options;
- you cannot go on (apa report --outcome blocked): set outcome to blocked and give the reason in summary;
- committing a material (apa material commit): a cross-host run cannot do it; say so in summary.
At the end, return one JSON object in the report structure: outcome is done or blocked; summary says in one sentence what the result is or where you are stuck; when done, spec must have every field the task instructions require.
Ending your turn ends this run: when waiting for background processes, CI or results, wait in the foreground instead of ending the turn first; when done you must return the report structure.
