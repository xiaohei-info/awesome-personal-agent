import "@testing-library/jest-dom/vitest";
import { beforeEach } from "vitest";
import { setChoice } from "./i18n";
import { setRawShown } from "./raw";
import { resetToasts } from "./ui/toast";

// jsdom 没有 ResizeObserver，图表容器要用。
globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
// jsdom 没有 PointerEvent，看板的指针拖放要用：按 MouseEvent 补上 pointerId 与 pointerType。
globalThis.PointerEvent ??= class extends MouseEvent {
  pointerId: number;
  pointerType: string;
  constructor(type: string, init: PointerEventInit = {}) {
    super(type, init);
    this.pointerId = init.pointerId ?? 0;
    this.pointerType = init.pointerType ?? "mouse";
  }
} as unknown as typeof PointerEvent;

// jsdom 的浏览器语言是 en-US；现有用例按中文界面断言，每个用例前固定为中文，需要英文的用例自己切换。
// 「显示原始值」默认关、提示条清空，每个用例前复位。
beforeEach(() => {
  setChoice("zh");
  setRawShown(false);
  resetToasts();
});
