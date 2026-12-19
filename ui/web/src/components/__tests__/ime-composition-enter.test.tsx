import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { ChatInput } from "@/components/chat/chat-input";
import { InlineEditText } from "@/components/ui/inline-edit-text";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key }),
}));

vi.mock("@/hooks/use-voice-recorder", () => ({
  useVoiceRecorder: () => ({
    isRecording: false,
    duration: 0,
    isSupported: false,
    startRecording: vi.fn(),
    stopRecording: vi.fn(),
    cancelRecording: vi.fn(),
  }),
}));

function setNativeValue(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto =
    el instanceof HTMLTextAreaElement
      ? HTMLTextAreaElement.prototype
      : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

function dispatchKeyDown(
  el: HTMLElement,
  opts: { key: string; isComposing?: boolean; keyCode?: number },
) {
  const event = new KeyboardEvent("keydown", {
    key: opts.key,
    bubbles: true,
    cancelable: true,
    isComposing: opts.isComposing ?? false,
    keyCode: opts.keyCode ?? 0,
  });
  el.dispatchEvent(event);
}

describe("IME composition Enter handling", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => {
      root.unmount();
    });
    container.remove();
  });

  it("ChatInput ignores Enter while IME composition is active (isComposing)", () => {
    const onSend = vi.fn();
    act(() => {
      root.render(
        <ChatInput
          onSend={onSend}
          onAbort={vi.fn()}
          isBusy={false}
          files={[]}
          onFilesChange={vi.fn()}
        />,
      );
    });

    const textarea = container.querySelector("textarea")!;
    expect(textarea).not.toBeNull();

    act(() => {
      setNativeValue(textarea, "xin chào");
    });

    act(() => {
      dispatchKeyDown(textarea, { key: "Enter", isComposing: true });
    });
    expect(onSend).not.toHaveBeenCalled();

    act(() => {
      dispatchKeyDown(textarea, { key: "Enter", keyCode: 229 });
    });
    expect(onSend).not.toHaveBeenCalled();

    act(() => {
      dispatchKeyDown(textarea, { key: "Enter", isComposing: false });
    });
    expect(onSend).toHaveBeenCalledTimes(1);
    expect(onSend).toHaveBeenCalledWith("xin chào", undefined);
  });

  it("InlineEditText ignores Enter and Escape while IME composition is active", () => {
    const onSave = vi.fn();
    act(() => {
      root.render(<InlineEditText value="hello" onSave={onSave} ariaLabel="edit" />);
    });

    const trigger = container.querySelector("button")!;
    expect(trigger).not.toBeNull();
    act(() => {
      trigger.click();
    });

    const input = container.querySelector("input")!;
    expect(input).not.toBeNull();

    act(() => {
      setNativeValue(input, "你好");
    });

    act(() => {
      dispatchKeyDown(input, { key: "Enter", isComposing: true });
    });
    expect(onSave).not.toHaveBeenCalled();

    act(() => {
      dispatchKeyDown(input, { key: "Enter", keyCode: 229 });
    });
    expect(onSave).not.toHaveBeenCalled();

    act(() => {
      dispatchKeyDown(input, { key: "Escape", isComposing: true });
    });
    expect(container.querySelector("input")).not.toBeNull();

    act(() => {
      dispatchKeyDown(input, { key: "Enter", isComposing: false });
    });
    expect(onSave).toHaveBeenCalledTimes(1);
    expect(onSave).toHaveBeenCalledWith("你好");
  });
});
