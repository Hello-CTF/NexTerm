import { describe, expect, it } from "vitest";
import {
  isEditableFile,
  isOpenableFile,
  previewKind,
  previewMime,
  textPreviewKind,
} from "../../features/files/fileTypes";
import { htmlPreviewDocument } from "../../features/files/TextPreview";

describe("file preview kinds", () => {
  it("opens common images, PDF, audio and video in a viewer", () => {
    expect(previewKind("a.PNG")).toBe("image");
    expect(previewKind("scan.pdf")).toBe("pdf");
    expect(previewKind("song.mp3")).toBe("audio");
    expect(previewKind("clip.webm")).toBe("video");
    expect(previewMime("a.jpg")).toBe("image/jpeg");
  });

  it("keeps formats webviews rarely decode download-only", () => {
    for (const name of ["photo.heic", "layers.psd", "scan.tiff", "movie.mkv", "doc.docx", "a.zip"]) {
      expect(previewKind(name)).toBeNull();
      expect(isOpenableFile(name)).toBe(false);
    }
  });

  it("treats viewer formats as openable but not as editable text", () => {
    expect(isOpenableFile("a.png")).toBe(true);
    expect(isEditableFile("a.png")).toBe(false);
    expect(isOpenableFile("main.go")).toBe(true);
    expect(previewKind("main.go")).toBeNull();
  });

  it("offers a rendered view for SVG, HTML and Markdown sources", () => {
    expect(textPreviewKind("logo.svg")).toBe("svg");
    expect(textPreviewKind("index.HTM")).toBe("html");
    expect(textPreviewKind("README.md")).toBe("markdown");
    expect(textPreviewKind("main.go")).toBeNull();
    expect(isEditableFile("logo.svg")).toBe(true);
  });
});

describe("htmlPreviewDocument", () => {
  const policy = (doc: string) => /<meta http-equiv="Content-Security-Policy" content="([^"]+)">/.exec(doc)?.[1] ?? "";

  it("blocks network loads and scripts before any content of the page", () => {
    const doc = htmlPreviewDocument('<html><head><link rel="stylesheet" href="https://x.test/a.css"></head></html>');
    expect(doc.startsWith('<meta http-equiv="Content-Security-Policy"')).toBe(true);
    expect(policy(doc)).toContain("default-src 'none'");
    expect(policy(doc)).not.toMatch(/https?:/);
  });

  it("keeps a leading doctype first so the page stays in standards mode", () => {
    const doc = htmlPreviewDocument("<!DOCTYPE html>\n<html><body>hi</body></html>");
    expect(doc.startsWith("<!DOCTYPE html>")).toBe(true);
    expect(doc.indexOf("Content-Security-Policy")).toBeLessThan(doc.indexOf("<html>"));
  });

  it("drops meta refreshes, which the policy does not cover", () => {
    const doc = htmlPreviewDocument('<meta http-equiv="refresh" content="0;url=https://x.test/"><p>x</p>');
    expect(doc).not.toContain("refresh");
    expect(doc).toContain("<p>x</p>");
  });
});
