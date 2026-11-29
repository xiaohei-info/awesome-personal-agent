import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ModelLine, modelName } from "./RunBits";

// 运行的模型与思考档（界面设计 §3.2）：执行者回报的实际值优先，写成产品名与思考档的中文；拿不到时才写「执行者自带」。
describe("模型与思考档", () => {
  it("模型 id 写成产品名", () => {
    expect(modelName("newapi/claude-opus-5-5")).toBe("Claude Opus 5.5");
    expect(modelName("claude-sonnet-5-5")).toBe("Claude Sonnet 5.5");
    expect(modelName("gpt-5-codex")).toBe("GPT 5 Codex");
  });

  it("执行者回报的值优先，出处写「执行者回报」；回报不到时退回生效值，再退回执行者自带", () => {
    const { rerender } = render(<ModelLine run={{ reported_model: "newapi/claude-opus-5-5", reported_thinking: "high", model_from: "own", thinking_from: "own" }} />);
    expect(screen.getByText("Claude Opus 5.5 · 思考 高（执行者回报）")).toHaveAttribute("title", "newapi/claude-opus-5-5 · high");
    rerender(<ModelLine run={{ model: "newapi/claude-opus-5-5", model_from: "reported", thinking: "medium", thinking_from: "settings" }} />);
    expect(screen.getByText("Claude Opus 5.5（执行者回报） · 思考 中（设置里的后台思考档）")).toBeInTheDocument();
    rerender(<ModelLine run={{ model_from: "own", thinking_from: "own" }} />);
    expect(screen.getByText("模型：执行者自带 · 思考：执行者自带")).toBeInTheDocument();
  });
});
