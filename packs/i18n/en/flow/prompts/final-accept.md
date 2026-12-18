---
agent: task
---
Step: final acceptance. On the latest commit of the integration branch (not on the default branch) walk through every flow of the acceptance_doc. Report the acceptance report as artifacts: [{"kind": "acceptance_report", "content": "<JSON text>"}] shaped {"flows": [{"id", "status": "pass|fail", "evidence"}]}, exactly one row per flow of the acceptance_doc, and answer each obligation in obligations[] (flow:<id>: a locator when it passes, fail when it does not). When everything passes, report advance with verification; when a flow fails, report again with the failures as findings (blockers with evidence), on to incremental planning.
