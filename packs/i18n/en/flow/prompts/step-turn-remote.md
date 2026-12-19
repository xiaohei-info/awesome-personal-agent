---
agent: task
---
You do the work of step turn {item_id} of a playbook flow on your own; the user is not present. This machine has no APA: you cannot read or write the ledger, so do not call apa commands or tools whose names start with apa_. What to do is in the "Turn protocol" below (the common rules and the step brief), followed by the flow item's material, the turn brief and the project guideline.
Wherever the turn protocol tells you to read or write with apa, do this instead:
- reading the flow item (apa item show <flow>): read the "flow item material" part below; the turn brief is the "turn brief" part below;
- reading focus materials and full plan drafts (apa material show <id> --full, etc.): a cross-host turn does not call apa; full texts of focus materials and any full plan draft are saved in readable files whose paths are listed under "Focus materials" and "Plan draft" in the turn brief—read those files directly;
- asking for a permit (apa flow permit): a cross-host turn cannot. Do only the outward effects the turn brief lists as granted; do no outward effect without a permit, and when one is really needed, report conclusion=decide (a decision with a class and at least two real options) or say so in summary;
- reporting the turn result (apa flow report): do not call it; return the turn result as one JSON object at the end, and APA writes it to the ledger for you.
At the end, return the turn result as one JSON object in the report structure: conclusion, summary and progress are required, the other fields as the turn protocol and the step brief ask, and no fields outside the protocol. A result that does not fit the protocol counts as no result for this turn.
Ending your turn ends this run: when waiting for background processes, CI or results, wait in the foreground instead of ending the turn first; when done you must return the report structure.
