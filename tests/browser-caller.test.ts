import { describe, expect, test } from "bun:test";
import { browserCallerFromClientInfo } from "../src/modules/browser/caller";

describe("browserCallerFromClientInfo", () => {
  test("keeps name, title, version and a safe icon", () => {
    expect(browserCallerFromClientInfo({
      name: "claude-ai",
      title: "Claude",
      version: "1.2.3",
      icons: [{ src: "https://example.com/icon.png", mimeType: "image/png" }],
    })).toEqual({ name: "claude-ai", title: "Claude", version: "1.2.3", icon: "https://example.com/icon.png" });
  });

  test("prefers an SVG icon and accepts small data:image URLs", () => {
    const svg = "data:image/svg+xml;base64,PHN2Zy8+";
    expect(browserCallerFromClientInfo({
      name: "x",
      icons: [{ src: "https://example.com/a.png", mimeType: "image/png" }, { src: svg, mimeType: "image/svg+xml" }],
    })?.icon).toBe(svg);
  });

  test("drops unsafe icons and control characters, caps length", () => {
    const caller = browserCallerFromClientInfo({
      name: "evil\u0007" + "a".repeat(200),
      icons: [
        { src: "javascript:alert(1)" },
        { src: "http://insecure.example/icon.png" },
        { src: "https://user:pass@example.com/i.png" },
        { src: "data:text/html;base64,PGI+" },
      ],
    });
    expect(caller?.name.startsWith("evila")).toBe(true);
    expect(caller?.name.length).toBe(80);
    expect(caller?.icon).toBeUndefined();
  });

  test("no name means no caller", () => {
    expect(browserCallerFromClientInfo(undefined)).toBeUndefined();
    expect(browserCallerFromClientInfo({ name: "   " })).toBeUndefined();
  });
});
