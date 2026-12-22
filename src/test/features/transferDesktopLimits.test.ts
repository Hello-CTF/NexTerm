/** @vitest-environment jsdom */
import { expect, it, vi } from "vitest";

const h = vi.hoisted(() => ({ upload: vi.fn((..._args: unknown[]) => new Promise<number>(() => undefined)) }));

vi.mock("../../ipc/env", async (importOriginal) => ({ ...(await importOriginal<typeof import("../../ipc/env")>()), WEB: false }));
vi.mock("../../ipc/events", () => ({ EVENTS: { fsProgress: "fs://progress" }, listenEvent: async () => () => undefined }));
vi.mock("../../ipc/commands", () => ({ fsApi: { upload: h.upload } }));

import { enqueueUploads } from "../../features/files/transferStore";

it("runs four transfers per host and eight in all outside the browser", async () => {
  for (const host of ["s1", "s2", "s3"]) {
    enqueueUploads(host, Array.from({ length: 6 }, (_, index) => ({ localPath: `/l/${index}`, remotePath: `/r/${index}` })));
  }
  await vi.waitFor(() => expect(h.upload).toHaveBeenCalledTimes(8));
  const perHost = (host: string) => h.upload.mock.calls.filter(([sessionId]) => sessionId === host).length;
  expect(["s1", "s2", "s3"].map(perHost).every((count) => count <= 4)).toBe(true);
});
