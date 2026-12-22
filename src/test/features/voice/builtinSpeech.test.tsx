// @vitest-environment jsdom
import { createElement } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({ desktop: true, mac: false }));
vi.mock("../../../ipc/env", async (original) => ({
  ...(await original<object>()),
  get DESKTOP() {
    return env.desktop;
  },
}));
vi.mock("../../../app/platform", async (original) => ({ ...(await original<object>()), isMac: () => env.mac }));

import { useBuiltinSpeech, type BuiltinSpeech } from "../../../features/voice/builtinSpeech";
import { mount, waitForRendered, type MountedView } from "../reactTestUtils";

const page = window as unknown as { wails?: unknown; webkitSpeechRecognition?: unknown };

let view: MountedView | undefined;
let current: BuiltinSpeech;

function Probe() {
  current = useBuiltinSpeech();
  return null;
}

function show() {
  view?.unmount();
  view = mount(createElement(Probe));
}

function android(available: boolean, onDevice: boolean) {
  page.wails = { startSpeech: vi.fn(), speechStatus: async () => ({ available, onDevice, service: "Speech Services" }) };
}

afterEach(() => {
  view?.unmount();
  view = undefined;
  delete page.wails;
  delete page.webkitSpeechRecognition;
  env.desktop = true;
  env.mac = false;
});

describe("the description of the engine without a key", () => {
  it.each([
    [true, false, "Processed by Speech Services", "goes to Speech Services"],
    [true, true, "Recognized on this device when possible", "Otherwise the audio goes to Speech Services"],
    [false, true, "Recognized on this device when possible", "not sent anywhere"],
    [false, false, "Unavailable in this environment", "no speech recognition service"],
  ])("says where Android sends the audio (service %s, on the device %s)", async (available, onDevice, description, privacy) => {
    android(available, onDevice);
    show();
    await waitForRendered(() => expect(current.description).toBe(description));
    expect(current.privacy).toContain(privacy);
    expect(current.label).toContain("System speech recognition");
  });

  it("names Apple in the macOS, iPhone and iPad apps", () => {
    page.webkitSpeechRecognition = class {};
    env.mac = true;
    show();
    expect(current.privacy).toContain("Apple");
    // Safari in browser mode keeps the text of browsers.
    env.desktop = false;
    show();
    expect(current.privacy).toContain("browser vendor");
  });

  it("says that the app has none where the web view has no recognition", () => {
    show();
    expect(current.description).toBe("Unavailable in this environment");
  });
});
