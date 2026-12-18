---
agent: task
---
Step: plan. Split the item into units that can be delivered on their own; report advance with plan: {"units": [...]}: for each unit an id (unique, at most 64 bytes), a title, a brief (what to do and how it is accepted; it becomes the unit item's body as written) and deps (the ids of units it depends on), and optionally repo (one of the project's repositories; the first when omitted). At most 500 units and 64 dependencies per unit, and the dependencies must not form a cycle; do not chain units that can run in parallel. A flow is planned once: a plan reported when the flow already has one is sent back (plan_exists).
