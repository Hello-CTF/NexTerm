/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AccountUser } from "../ipc/authApi";

vi.mock("../features/auth/crypto", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../features/auth/crypto")>();
	return { ...actual, unwrapDEKWithPassword: vi.fn().mockResolvedValue(new Uint8Array(32).fill(6)), wrapDEKWithPassword: vi.fn(), wrapDEKWithRecovery: vi.fn(async () => new Uint8Array(1)) };
});

import { unwrapDEKWithPassword, wrapDEKWithPassword } from "../features/auth/crypto";
import { useAuth } from "../features/auth/store";
import { useUi } from "../app/store";
import {
	authApi,
	getCsrfToken,
	SESSION_EXPIRED_EVENT,
	SESSION_IDENTITY_CHANGED_EVENT,
	setCsrfToken,
} from "../ipc/authApi";

const USER_A: AccountUser = {
	id: "u-a",
	username: "alice",
	display_name: "Alice",
	role: "user",
	state: "active",
	must_change_password: false,
	mfa_enabled: false,
	created_at: 1,
	updated_at: 1,
	last_login_at: 1,
};
const USER_B: AccountUser = { ...USER_A, id: "u-b", username: "bob", display_name: "Bob" };

let expired: import("vitest").Mock<() => void>;
let identityChanged: import("vitest").Mock<() => void>;

beforeEach(() => {
	vi.clearAllMocks();
	sessionStorage.clear();
	(window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
	setCsrfToken(null);
	useAuth.setState({
		status: { initialized: true, registration_open: false, auth: "on" },
		user: USER_A,
		dek: null,
		gate: "ready",
		error: null,
		cleanupError: null,
	});
	setCsrfToken("csrf-a", "tag-a");
	useUi.setState({ workspaces: [], sessions: [], activeWorkspaceId: null, toasts: [] });
	expired = vi.fn();
	identityChanged = vi.fn();
	window.addEventListener(SESSION_EXPIRED_EVENT, expired);
	window.addEventListener(SESSION_IDENTITY_CHANGED_EVENT, identityChanged);
});

afterEach(() => {
	window.removeEventListener(SESSION_EXPIRED_EVENT, expired);
	window.removeEventListener(SESSION_IDENTITY_CHANGED_EVENT, identityChanged);
	setCsrfToken(null);
	useAuth.setState({ user: null, dek: null, gate: "loading", error: null, cleanupError: null });
	useUi.setState({ workspaces: [], sessions: [], activeWorkspaceId: null, toasts: [] });
	vi.unstubAllGlobals();
});

function jsonResponse(status: number, body: unknown): Response {
	return {
		ok: status >= 200 && status < 300,
		status,
		text: async () => JSON.stringify(body),
	} as Response;
}

async function expectLateMeIsolated(status: number, throughRefresh = false): Promise<void> {
	let respond!: (response: Response) => void;
	const meResponse = new Promise<Response>((resolve) => {
		respond = resolve;
	});
	const calls: string[] = [];
	const fetchMock = vi.fn((input: string) => {
		const url = String(input);
		calls.push(url);
		if (url === "/auth/status") {
			return Promise.resolve(jsonResponse(200, { initialized: true, registration_open: false, auth: "on" }));
		}
		if (url === "/auth/me") return meResponse;
		if (url === "/auth/logout") return Promise.resolve(jsonResponse(200, { ok: true }));
		if (url === "/auth/login") {
			return Promise.resolve(jsonResponse(200, { user: USER_B, csrf_token: "csrf-b", session_tag: "tag-b", mfa_required: false }));
		}
		if (url === "/auth/dek") {
			return Promise.resolve(jsonResponse(200, {
				dek_envelope: "",
				kdf_salt: "",
				kdf_params: "{}",
				recovery_envelope: "",
				recovery_hash: "",
			}));
		}
		return Promise.reject(new Error(`unexpected fetch: ${url}`));
	});
	vi.stubGlobal("fetch", fetchMock);
	const meA = throughRefresh ? useAuth.getState().refresh() : authApi.me();
	await vi.waitFor(() => expect(calls).toContain("/auth/me"));

	await useAuth.getState().login("bob", "password");
	expect(useAuth.getState().user?.id).toBe(USER_B.id);
	expect(useAuth.getState().gate).toBe("ready");
	expect(getCsrfToken()).toBe("csrf-b");
	const workspaceB = {
		id: "ws-b",
		kind: "session",
		title: "B device",
		closable: true,
		sessionId: "s-b",
		assetId: "device/b",
		assetKind: "device",
		panes: [{ id: "p-b", activeTabId: "t-b", tabs: [{ id: "t-b", tabId: "backend-b", kind: "terminal", sessionId: "s-b", title: "B terminal", closable: true }] }],
		activePaneId: "p-b",
	} as never;
	useUi.setState({ workspaces: [workspaceB], activeWorkspaceId: "ws-b" });

	respond(jsonResponse(status, status === 200
		? { user: USER_A, csrf_token: "csrf-a-late", session_tag: "tag-a-late", mfa_required: false }
		: { error: { code: "forbidden", message: "session expired" } }));
	if (throughRefresh) await meA;
	else await expect(meA).rejects.toMatchObject({ code: "account_changed" });
	expect(expired).not.toHaveBeenCalled();
	expect(identityChanged).not.toHaveBeenCalled();
	expect(useAuth.getState().user?.id).toBe(USER_B.id);
	expect(useAuth.getState().gate).toBe("ready");
	expect(getCsrfToken()).toBe("csrf-b");
	expect(useUi.getState().workspaces).toEqual([workspaceB]);
	expect(useUi.getState().activeWorkspaceId).toBe("ws-b");
}

describe("authApi account epoch isolation", () => {
	it("does not restore A identity or CSRF when me returns a late 200 after B password login", async () => {
		await expectLateMeIsolated(200);
	});

	it("does not clear B when me returns a late 401 after B password login", async () => {
		await expectLateMeIsolated(401);
	});

	it("refresh ignores a late account_changed instead of clearing B", async () => {
		await expectLateMeIsolated(200, true);
	});

	it("does not finalize an old logout over a newly adopted B session", async () => {
		let respond!: (response: Response) => void;
		const logoutResponse = new Promise<Response>((resolve) => {
			respond = resolve;
		});
		const fetchMock = vi.fn(() => logoutResponse);
		vi.stubGlobal("fetch", fetchMock);
		const logoutA = useAuth.getState().logout();
		await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));
		setCsrfToken("csrf-b", "tag-b");
		useAuth.setState({ user: USER_B, gate: "ready" });

		respond(jsonResponse(200, { ok: true }));
		await logoutA;
		expect(useAuth.getState().user?.id).toBe(USER_B.id);
		expect(useAuth.getState().gate).toBe("ready");
		expect(getCsrfToken()).toBe("csrf-b");
		expect(expired).not.toHaveBeenCalled();
	});
});

describe("a session that changes while a key is derived", () => {
	const sessionOf = (user: AccountUser, tag: string) => ({ user, csrf_token: `csrf-${tag}`, session_tag: tag, mfa_required: false });

	function serve(overrides: Record<string, () => Response> = {}) {
		const posts: string[] = [];
		vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
			const url = String(input);
			posts.push(`${init?.method} ${url}`);
			if (overrides[`${init?.method} ${url}`]) return overrides[`${init?.method} ${url}`]!();
			if (url === "/auth/me") return jsonResponse(200, sessionOf(USER_B, "tag-b"));
			if (url === "/auth/login") return jsonResponse(200, sessionOf(USER_A, "tag-a2"));
			if (url === "/auth/totp/login") return jsonResponse(200, sessionOf(USER_A, "tag-a3"));
			if (url === "/auth/dek") return jsonResponse(200, { dek_envelope: "", kdf_salt: "", kdf_params: "{}", recovery_envelope: "", recovery_hash: "" });
			return jsonResponse(200, { ok: true });
		}));
		return posts;
	}

	// The next derivation waits for finish and then gives this key.
	function slowKey() {
		const key = new Uint8Array(32).fill(9);
		let finish!: () => void;
		const wait = new Promise<void>((resolve) => { finish = resolve; });
		vi.mocked(unwrapDEKWithPassword).mockImplementationOnce(async () => { await wait; return key; });
		return { key, finish, started: () => vi.waitFor(() => expect(unwrapDEKWithPassword).toHaveBeenCalled()) };
	}

	const sessionEnds = () => window.dispatchEvent(new CustomEvent(SESSION_EXPIRED_EVENT));
	const keysInStorage = () => Object.keys(sessionStorage).filter((name) => name.includes("sessionDek"));

	it.each([
		["unlockDEK", () => useAuth.getState().unlockDEK("pw")],
		["verifyPassword", () => useAuth.getState().verifyPassword("pw")],
		["changePassword", () => useAuth.getState().changePassword("pw", "next")],
	])("%s keeps the key of A away from B", async (_name, run) => {
		const posts = serve();
		const slow = slowKey();
		const running = run();
		const failed = expect(running).rejects.toMatchObject({ code: "account_changed", message: expect.stringContaining("sign-in changed in another tab") });
		await slow.started();
		await authApi.me();
		expect(useAuth.getState().user?.id).toBe(USER_B.id);
		slow.finish();
		await failed;
		expect(useAuth.getState()).toMatchObject({ user: USER_B, dek: null, gate: "ready" });
		expect(keysInStorage()).toEqual([]);
		expect(slow.key.every((byte) => byte === 0)).toBe(true);
		expect(posts).not.toContain("POST /auth/password");
	});

	it.each([
		["a password", () => useAuth.getState().login("alice", "pw")],
		["a second factor", () => {
			useAuth.setState({ pendingMfa: { ticket: "t", username: "alice", password: "pw" } });
			return useAuth.getState().verifyMfa("123456");
		}],
	])("a session that ends during sign-in with %s leads back to the sign-in with a reason", async (_name, run) => {
		useAuth.setState({ user: null, gate: "login" });
		serve();
		const slow = slowKey();
		const failed = expect(run()).rejects.toMatchObject({ code: "account_changed" });
		await slow.started();
		sessionEnds();
		slow.finish();
		await failed;
		expect(useAuth.getState()).toMatchObject({ user: null, dek: null, gate: "login", pendingMfa: null });
		expect(useAuth.getState().error?.message).toContain("The session ended before this was finished");
		expect(keysInStorage()).toEqual([]);
		expect(slow.key.every((byte) => byte === 0)).toBe(true);
	});

	it("does not upload the first key of A into the account of B", async () => {
		useAuth.setState({ user: null, gate: "login" });
		const posts = serve({ "GET /auth/dek": () => jsonResponse(404, { error: { code: "not_found", message: "none" } }) });
		let finish!: () => void;
		vi.mocked(wrapDEKWithPassword).mockImplementationOnce(() => new Promise((resolve) => {
			finish = () => resolve({ envelope: new Uint8Array(1), salt: new Uint8Array(1), params: "{}" });
		}));
		const failed = expect(useAuth.getState().login("alice", "pw")).rejects.toMatchObject({ code: "account_changed" });
		await vi.waitFor(() => expect(wrapDEKWithPassword).toHaveBeenCalled());
		await authApi.me();
		finish();
		await failed;
		expect(posts).not.toContain("POST /auth/dek");
		expect(useAuth.getState()).toMatchObject({ user: USER_B, dek: null });
	});

	it("does not give B the key of a password reset of A", async () => {
		useAuth.setState({ user: { ...USER_A, state: "reset_required" }, gate: "reset_required" });
		serve();
		vi.mocked(wrapDEKWithPassword).mockResolvedValueOnce({ envelope: new Uint8Array(1), salt: new Uint8Array(1), params: "{}" });
		await expect(useAuth.getState().completeResetRequired("temp", "next")).rejects.toMatchObject({ code: "account_changed" });
		expect(useAuth.getState()).toMatchObject({ user: USER_B, dek: null });
		// The server has saved the password, so the new recovery key of A must not be lost.
		expect(useAuth.getState().pendingRecoveryKey?.note).toContain("password of alice is saved");
	});

	it("keeps the key in use when the same account only got a new session", async () => {
		const inUse = new Uint8Array(32).fill(5);
		useAuth.setState({ dek: inUse });
		serve({ "GET /auth/me": () => jsonResponse(200, sessionOf(USER_A, "tag-a9")) });
		let finish!: () => void;
		vi.mocked(wrapDEKWithPassword).mockImplementationOnce(() => new Promise((resolve) => {
			finish = () => resolve({ envelope: new Uint8Array(1), salt: new Uint8Array(1), params: "{}" });
		}));
		const failed = expect(useAuth.getState().changePassword("pw", "next")).rejects.toMatchObject({ code: "account_changed", message: expect.stringContaining("sign-in changed in another tab") });
		await vi.waitFor(() => expect(wrapDEKWithPassword).toHaveBeenCalled());
		await authApi.me();
		finish();
		await failed;
		expect(useAuth.getState().dek).toEqual(new Uint8Array(32).fill(5));
	});
});

describe("a session that changes while the server saves a password or a first key", () => {
	const sessionOf = (user: AccountUser, tag: string) => ({ user, csrf_token: `csrf-${tag}`, session_tag: tag, mfa_required: false });
	const envelope = { envelope: new Uint8Array(1), salt: new Uint8Array(1), params: "{}" };
	const ends: [string, () => Promise<unknown>][] = [
		["ends", async () => window.dispatchEvent(new CustomEvent(SESSION_EXPIRED_EVENT))],
		["becomes the one of B", () => authApi.me()],
	];

	// The saving request waits for answer(); everything else is answered at once.
	function serve(saving: string) {
		let answer!: (response: Response) => void;
		let lose!: () => void;
		const saved = new Promise<Response>((resolve, reject) => { answer = resolve; lose = () => reject(new TypeError("Failed to fetch")); });
		let sent = false;
		vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
			const request = `${init?.method} ${String(input)}`;
			if (request === saving) { sent = true; return saved; }
			if (request === "GET /auth/me") return jsonResponse(200, sessionOf(USER_B, "tag-b"));
			if (request === "POST /auth/login") return jsonResponse(200, sessionOf(USER_A, "tag-a2"));
			if (request === "GET /auth/dek") return saving === "POST /auth/dek"
				? jsonResponse(404, { error: { code: "not_found", message: "none" } })
				: jsonResponse(200, { dek_envelope: "", kdf_salt: "", kdf_params: "{}", recovery_envelope: "", recovery_hash: "" });
			return jsonResponse(200, { ok: true });
		}));
		return { answer, lose, waiting: () => vi.waitFor(() => expect(sent).toBe(true)) };
	}

	beforeEach(() => {
		useAuth.setState({ encrypted: false, pendingRecoveryKey: null, pendingMfa: null });
		vi.mocked(wrapDEKWithPassword).mockResolvedValue(envelope);
	});
	const wrappedKey = () => vi.mocked(wrapDEKWithPassword).mock.lastCall![1];
	const wiped = (key: Uint8Array) => key.every((byte) => byte === 0);

	it.each(ends)("shows the new recovery key when the session %s during a password change", async (_name, end) => {
		const server = serve("POST /auth/password");
		vi.mocked(unwrapDEKWithPassword).mockResolvedValueOnce(new Uint8Array(32).fill(9));
		const running = useAuth.getState().changePassword("pw", "next");
		await server.waiting();
		await end();
		const user = useAuth.getState().user;
		server.answer(jsonResponse(200, { ok: true }));
		const issue = await running;
		expect(issue!.note).toContain("password of alice is saved");
		expect(useAuth.getState()).toMatchObject({ user, dek: null, pendingRecoveryKey: issue, error: null });
		expect(wiped(wrappedKey())).toBe(true);
	});

	it.each(ends)("shows the recovery key when the session %s while the first key is saved", async (_name, end) => {
		useAuth.setState({ user: null, gate: "login" });
		const server = serve("POST /auth/dek");
		const failed = expect(useAuth.getState().login("alice", "pw")).rejects.toMatchObject({ code: "account_changed" });
		await server.waiting();
		await end();
		server.answer(jsonResponse(200, { ok: true }));
		await failed;
		expect(useAuth.getState().dek).toBeNull();
		expect(useAuth.getState().pendingRecoveryKey?.note).toContain("first key of alice is saved");
		expect(wiped(wrappedKey())).toBe(true);
	});

	it.each(ends)("says that nothing is saved when the server refused and the session %s", async (_name, end) => {
		const server = serve("POST /auth/password");
		const failed = expect(useAuth.getState().changePassword("pw", "next")).rejects.toMatchObject({ code: "account_changed" });
		await server.waiting();
		await end();
		const user = useAuth.getState().user;
		expired.mockClear();
		server.answer(jsonResponse(401, { error: { code: "forbidden", message: "session expired" } }));
		await failed;
		expect(expired).not.toHaveBeenCalled();
		expect(useAuth.getState()).toMatchObject({ user, pendingRecoveryKey: null });
		expect(wiped(wrappedKey())).toBe(true);
	});

	it.each([
		["the connection breaks", (server: ReturnType<typeof serve>) => server.lose()],
		["a proxy answers", (server: ReturnType<typeof serve>) => server.answer({ ok: false, status: 502, text: async () => "<html>" } as Response)],
	])("says that the outcome is unknown when %s", async (_name, breakOff) => {
		const server = serve("POST /auth/password");
		const failed = expect(useAuth.getState().changePassword("pw", "next")).rejects.toMatchObject({ message: expect.stringContaining("not known whether the password was changed") });
		await server.waiting();
		breakOff(server);
		await failed;
		expect(useAuth.getState()).toMatchObject({ user: USER_A, pendingRecoveryKey: null });
		expect(wiped(wrappedKey())).toBe(true);
	});

	it("tells an encrypted account that its new password is saved", async () => {
		useAuth.setState({ encrypted: true });
		const server = serve("POST /auth/password");
		const failed = expect(useAuth.getState().changePassword("pw", "next")).rejects.toMatchObject({ message: expect.stringContaining("password of alice is saved") });
		await server.waiting();
		await ends[0]![1]();
		server.answer(jsonResponse(200, { ok: true }));
		await failed;
	});

	it("keeps the key in use, and wraps it even when it is locked meanwhile", async () => {
		useAuth.setState({ dek: new Uint8Array(32).fill(5) });
		let finish!: () => void;
		vi.mocked(wrapDEKWithPassword).mockImplementationOnce(async () => { await new Promise<void>((resolve) => { finish = resolve; }); return envelope; });
		const server = serve("POST /auth/password");
		const running = useAuth.getState().changePassword("pw", "next");
		await vi.waitFor(() => expect(wrapDEKWithPassword).toHaveBeenCalled());
		useAuth.getState().lockDEK();
		expect(wrappedKey()).toEqual(new Uint8Array(32).fill(5));
		finish();
		await server.waiting();
		server.answer(jsonResponse(200, { ok: true }));
		expect((await running)!.note).toBeUndefined();
	});

	it("keeps the recovery key of a password change that finishes during a sign-out", async () => {
		const server = serve("POST /auth/logout");
		const leaving = useAuth.getState().logout();
		await server.waiting();
		const issue = await useAuth.getState().changePassword("pw", "next");
		server.answer(jsonResponse(200, { ok: true }));
		await leaving;
		expect(useAuth.getState()).toMatchObject({ user: null, dek: null, pendingRecoveryKey: issue });
	});
});
