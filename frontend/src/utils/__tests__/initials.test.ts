import { describe, expect, it } from "vitest";
import { initialsOf } from "../initials";

describe("initialsOf", () => {
  it("uses the first and last word", () => {
    expect(initialsOf("Nico Bana")).toBe("NB");
  });

  it("doubles a single word's initial", () => {
    expect(initialsOf("Cher")).toBe("CH");
  });

  it("falls back for empty and missing labels", () => {
    expect(initialsOf("")).toBe("◆");
    expect(initialsOf(null)).toBe("◆");
    expect(initialsOf(undefined)).toBe("◆");
  });

  it("ignores separators", () => {
    expect(initialsOf("Jean-Luc Picard")).toBe("JP");
  });
});
