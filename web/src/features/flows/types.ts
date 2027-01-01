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
  budget: {
    max_turns: number;
    max_again: number;
    max_idle: number;
    max_parallel?: number;
    max_fixes?: number;
    max_fixes_per_unit?: number;
    deadline?: string;
  };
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
    plan?: { rev: number; draft?: PlanDraft; change?: PlanChange };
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

/** Who plays a role now and with what; complexity: in the units of that complexity. */
export interface RoleView {
  role: string;
  complexity?: string;
  /** An executor id, a list of them (one priority tier), or a list of tiers. */
  executor?: string | (string | string[])[];
  model?: string;
  thinking?: string;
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
  roles?: RoleView[];
}

// Plan read model & revision types (GET /flows/{id}/plan, /plan/units/{unit}, /plan/revisions, POST /flows/{id}/amend).

export interface PlanDraft {
  blob: string;
  digest: string;
  turn: string;
  step: string;
  units: number;
}

export interface PlanChange {
  blob: string;
  base_rev: number;
  by?: string;
  ops: string;
  reason?: string;
}

export interface PlanRow {
  id: string;
  item: string;
  title: string;
  state: string;
  phase: string;
  depth: number;
  seq: number;
  weight: number;
  repo?: string;
  deps?: string[];
  fix_of?: string[];
  fix_for?: string;
  held?: boolean;
  parked?: boolean;
  complexity?: string;
}

export interface FixesUse {
  used: number;
  max: number;
}

export interface PlanView {
  flow: string;
  rev: number;
  draft?: PlanDraft;
  change?: PlanChange;
  counts: Record<string, number>;
  fixes: FixesUse;
  total: number;
  units: PlanRow[];
  next_cursor?: string;
}

export interface Claim {
  kind: string;
  id: string;
}

export interface PlanUnitView extends PlanRow {
  body: string;
  contract?: unknown;
  inputs?: string[];
  outputs?: string[];
  scope?: string[];
  claims?: Claim[];
  rev: number;
  satisfies?: boolean;
  dropped?: string;
  dependents?: string[];
  progress?: UnitView;
}

export interface PlanRevision {
  seq: number;
  at: string;
  type: string;
  by: string;
  reason?: string;
  payload: {
    rev?: number;
    base_rev?: number;
    via?: string;
    by?: string;
    ops?: string;
    units?: number;
    edges?: number;
    delta_blob?: string;
    decision?: number;
    reason?: string;
    handled?: string[];
  };
}

export type PlanOp =
  | {
      op: "add_unit";
      id: string;
      title: string;
      brief: string;
      purpose: "scope" | "fix";
      repo?: string;
      deps?: string[];
      inputs?: string[];
      outputs?: string[];
      scope?: string[];
      claims?: Claim[];
      contract?: Record<string, unknown>;
      held?: boolean;
      fix_of?: string[];
    }
  | { op: "add_dep"; from: string; to: string }
  | { op: "abandon_unit"; unit: string; satisfies_dependents?: boolean }
  | { op: "hold_unit"; unit: string; held: boolean };

// Turn obligations read model (GET /turns/{id}/obligations).

export interface DerivedObligation {
  id: string;
  text?: string;
  category: string;
  source?: string;
}

export interface ObligationsRef {
  blob: string;
  count: number;
  digest: string;
  truncated?: number;
  unresolved?: string[];
  invalid?: string[];
}

export interface ObligationAnswer {
  id: string;
  status: "pass" | "fail" | "na";
  locator?: string;
  note?: string;
}

export interface ObligationsVerdict {
  met: boolean;
  missing: number;
  failed: number;
  invalid: number;
  examples?: string[];
}

export interface TurnObligationsView {
  turn: string;
  flow: string;
  step: string;
  ref?: ObligationsRef;
  obligations: DerivedObligation[];
  answers?: ObligationAnswer[];
  verdict?: ObligationsVerdict;
}
