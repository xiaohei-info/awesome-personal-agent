// Shared types for GET /v1/flows and GET /v1/flows/{id} (Appendix B.2, Issue #706).

export interface UnitsSummary {
  total: number;
  done: number;
  running: number;
  needs_owner?: number;
  pending?: number;
  dropped?: number;
}

export interface ActiveRunRef {
  run: string;
  turn?: string;
  unit?: string;
  unit_title?: string;
  step?: string;
  executor?: string;
  started_at?: string;
}

export type FlowRisk = "stuck" | "needs_you" | "normal";

export interface FlowSummary {
  id: string;
  title: string;
  project?: string;
  phase: string;
  driver: string;
  coordinator?: string;
  playbook?: string;
  step?: string;
  step_index?: number;
  step_total?: number;
  gen: number;
  turns: number;
  max_turns?: number;
  wait?: string;
  parent_flow?: string;
  origin?: string;
  subjects?: string[];
  train_reason?: string;
  ask_code?: string;
  ask_class?: string;
  ask_summary?: string;
  units?: UnitsSummary;
  active_runs?: ActiveRunRef[];
  risk?: FlowRisk;
  guaranteed?: boolean;
  created_at?: string;
  updated_at: string;
}

export interface RunBrief {
  id: string;
  state: string;
  started_at?: string;
  model?: string;
  thinking?: string;
  steerable?: boolean;
}

export interface Finding {
  id: string;
  severity: string;
  evidence?: string;
  status: string;
  pre_existing?: boolean;
}

export interface FlowAsk {
  code?: string;
  question?: string;
  params?: Record<string, string>;
  resolution?: unknown;
}

export interface FlowStepDef {
  id: string;
  role?: string;
  gate?: string;
  wait?: string;
  expand?: { unit: string; max_parallel?: number };
  subflow?: string;
  on?: Record<string, string>;
  effects?: string[];
  pass?: string[];
}

export interface FlowChange {
  files: number;
  additions: number;
  deletions: number;
  paths?: string[];
  affects_runtime?: boolean;
}

export interface FlowWait {
  kind: string;
  since?: string;
  until?: string;
  ref?: string;
  fact?: { type: string; key?: string };
}

export interface FlowTurnState {
  id: string;
  no: number;
  gen: number;
  step: string;
  executor: string;
  run?: string;
  role?: string;
  runner?: string;
  tried?: (string | { executor: string; retry_after?: string })[];
  cause?: string;
}

export interface FlowSpec {
  driver: string;
  coordinator?: string;
  playbook?: string;
  origin?: string;
  parent_flow?: string;
  unit?: string;
  until?: string;
  cadence?: string;
  graph?: { id?: string; steps: FlowStepDef[] };
  train?: { project: string; members: string[]; reason: string };
  budget: { max_turns: number; max_again: number; max_idle: number; max_parallel?: number; deadline?: string };
  state: {
    step: string;
    gen: number;
    turns: number;
    idle: number;
    again?: Record<string, number>;
    granted_turns?: number;
    wait?: FlowWait;
    turn?: FlowTurnState;
    change?: FlowChange;
    source_change?: FlowChange;
    review?: { gen: number; open: number; round?: number; reviewed_commit?: string; reviewed_turn?: string };
    asked?: { origin?: string; code?: string; class?: string; question?: string; permit?: string };
    capacity_since?: string;
  };
}

export interface TurnView {
  id: string;
  no: number;
  gen: number;
  step?: string;
  executor?: string;
  phase: string;
  conclusion?: string;
  summary?: string;
  evidence?: string[];
  assumptions?: string[];
  rollback?: string;
  verification?: string;
  blockers?: Finding[];
  supplement?: boolean;
  created_at: string;
  updated_at?: string;
  older?: boolean;
  history?: boolean;
}

export interface PermitRow {
  id: string;
  effect: string;
  subject: string;
  state: string;
  via: string;
}

export interface FailoverView {
  to: string;
  role: string;
  runner: string;
}

export interface UnitView {
  id: string;
  title: string;
  deps?: string[];
  item?: string;
  state: string;
  phase?: string;
  step?: string;
  steps?: string[];
  turns?: number;
  max_turns?: number;
  rework?: number;
  max_rework?: number;
  idle?: number;
  max_idle?: number;
  open_blockers?: number;
  blockers?: Finding[];
  wait?: string;
  ask?: FlowAsk;
  ask_class?: string;
  executor?: string;
  turn_id?: string;
  turn_no?: number;
  run?: RunBrief;
  failover?: FailoverView;
  commit?: string;
  updated_at?: string;
}

export interface FlowView {
  id: string;
  title: string;
  project?: string;
  phase: string;
  created_at?: string;
  updated_at?: string;
  flow: FlowSpec;
  subjects: string[];
  next_period?: string;
  turns: TurnView[];
  permits: PermitRow[];
  ask?: FlowAsk;
  guaranteed: boolean;
  current_run?: RunBrief;
  blockers?: Finding[];
  units: UnitView[];
  failover?: FailoverView;
}
