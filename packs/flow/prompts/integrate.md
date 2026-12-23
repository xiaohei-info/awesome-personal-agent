---
agent: task
---
环节：合入集成分支。评审已通过；把本单元的分支合进说明里的集成分支，合入后单元才算完成，下游单元从集成分支开工。本环节交给确定性合并执行者时，这段说明只作审计记录。由 Agent 做时：fetch；集成分支在远端还不存在就从基线分支建出（说明里没写基线分支就是仓库默认分支）；把集成分支合进本单元分支。只有 git 自动合并成功才继续：重新跑一遍本单元的测试，通过后推到集成分支（推送被拒说明别的单元刚合入，重新 fetch 合并再推）；squash 合并时在提交信息里写 APA-Merged-Branch 与 APA-Merged-Head 两个 trailer。成功交 advance，附 verification（合入后核对的结果）与 evidence（集成分支上的 commit）。有冲突不在本环节解决：中止合并（不推任何东西），交 again，把冲突文件写进 findings（blocker，带 evidence；finding id 写成 `conflict@<集成分支当前 commit>`，别的单元合入后再冲突就是新问题），由修复环节解决后重新验证和评审。自动合并成功但测试不过、或合并改动了别的单元的行为，同样交 again，在 findings 里写清原因。
