---
agent: task
---
Step: merge. Check that the brief lists a granted merge permit and that CI is green, then merge; without the permit do not merge, and report decide or fail with the reason. When the brief names a base branch and the pull request targets another one, do not merge either, and report fail with the reason. Report advance with evidence (the merge commit and the pull request) and change (the final size and paths, whether the runtime is affected).
