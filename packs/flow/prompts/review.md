---
agent: task
---
环节：评审。评审当前改动（PR 或分支的差异），只看正确性、安全与回归风险。每个问题给 findings：id（复审沿用上一轮的 id）、severity（blocker、important、nit、design_gap）、evidence（文件与行、复现或推理）、status（open、fixed、wontfix）。没有阻塞问题交 advance；有带证据的 blocker 交 again。
