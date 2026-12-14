import { describe, expect, it } from "vitest";
import { describeSender, senderText } from "./describe-sender";

const contacts: Record<string, { display_name?: string; username?: string; tenant_user_id?: string }> = {
  "111": { display_name: "Nguyen Van A", username: "nva", tenant_user_id: "thanhvt" },
  "222": { display_name: "Tran B" },
};
const resolve = (id: string) => contacts[id] ?? null;

describe("describeSender", () => {
  it("puts the merged tenant user first and keeps name and ID", () => {
    expect(describeSender("111", resolve)).toEqual({
      primary: "thanhvt",
      secondary: "Nguyen Van A · @nva · 111",
    });
  });

  it("shows the user ID typed at browser login", () => {
    expect(describeSender("0b6e-uuid", resolve, { user_id: "dragon" })).toEqual({
      primary: "dragon",
      secondary: "0b6e-uuid",
    });
  });

  it("uses the contact name when not merged", () => {
    expect(describeSender("222", resolve)).toEqual({ primary: "Tran B", secondary: "222" });
  });

  it("falls back to pairing metadata for senders without a contact", () => {
    expect(describeSender("333", resolve, { display_name: "Le C", username: "lec" })).toEqual({
      primary: "Le C · @lec",
      secondary: "333",
    });
  });

  it("uses chat_title for group pairings", () => {
    expect(describeSender("group:telegram:-100", resolve, { chat_title: "Team chat" })).toEqual({
      primary: "Team chat",
      secondary: "group:telegram:-100",
    });
  });

  it("labels a group by who asked to pair it when it has no name", () => {
    const label = (name: string) => `Group requested by ${name}`;
    expect(describeSender("group:zgr-1", resolve, { requested_by: "Le C" }, label)).toEqual({
      primary: "Group requested by Le C",
      secondary: "group:zgr-1",
    });
  });

  it("shows only the formatted ID when nothing is known", () => {
    expect(describeSender("444", resolve)).toEqual({ primary: "#444", secondary: null });
  });
});

describe("senderText", () => {
  it("adds the ID in brackets when a name is known", () => {
    expect(senderText("222", describeSender("222", resolve))).toBe("Tran B (222)");
  });

  it("is the raw ID when nothing is known", () => {
    expect(senderText("444", describeSender("444", resolve))).toBe("444");
  });
});
