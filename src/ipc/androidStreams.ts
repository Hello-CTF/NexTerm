import { bytesToBase64, decodeBase64 } from "../ui/base64";
import type { StreamResponse } from "./bindings/github.com/Hello-CTF/NexTerm/cmd/nexterm-desktop/models";

// The Wails stream transport posts bodies and headers to /wails/stream/. An Android WebView hands neither to the app,
// so there each of those requests travels as a runtime call instead, which the Go side replays on the same handler
// (cmd/nexterm-desktop/stream_tunnel.go). Batching, ordering and backpressure stay those of the stream runtime.

const STREAM_PATH = "/wails/stream/";

type StreamCall = (request: { path: string; method: string; headers: Record<string, string>; body: string }) =>
  Promise<StreamResponse> & { cancel?: () => unknown };

function aborted(): DOMException {
  return new DOMException("The stream request was aborted", "AbortError");
}

async function tunnel(call: StreamCall, path: string, init: RequestInit): Promise<Response> {
  const signal = init.signal;
  if (signal?.aborted) throw aborted();
  const body = init.body as Uint8Array | null | undefined;
  const pending = call({
    path,
    method: init.method ?? "GET",
    headers: Object.fromEntries(new Headers(init.headers).entries()),
    body: body ? bytesToBase64(body) : "",
  });
  let abort: (() => void) | undefined;
  try {
    const answer = await (signal
      ? Promise.race([
          pending,
          new Promise<never>((_, reject) => {
            abort = () => {
              reject(aborted());
              // Releases the poll the Go side holds.
              void pending.cancel?.();
            };
            signal.addEventListener("abort", abort, { once: true });
          }),
        ])
      : pending);
    return new Response(answer.status === 204 || !answer.body ? null : decodeBase64(answer.body) as Uint8Array<ArrayBuffer>, {
      status: answer.status,
      headers: (answer.headers ?? {}) as Record<string, string>,
    });
  } finally {
    if (abort) signal?.removeEventListener("abort", abort);
  }
}

let installed = false;

// installAndroidStreams redirects the stream requests of the page; every other request keeps the original fetch.
export function installAndroidStreams(call: StreamCall, target: { fetch: typeof fetch } = window): void {
  if (installed) return;
  installed = true;
  const original = target.fetch.bind(target);
  const prefix = window.location.origin + STREAM_PATH;
  target.fetch = (input, init) =>
    typeof input === "string" && input.startsWith(prefix)
      ? tunnel(call, input.slice(window.location.origin.length), init ?? {})
      : original(input, init);
}

export function resetAndroidStreamsForTest(): void {
  installed = false;
}
