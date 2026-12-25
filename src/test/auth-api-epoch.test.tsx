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
		pendingRecoveryKey: null,
		droppedKeyNotice: null,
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
		expect(useAuth.getState().pendingRecoveryKey).toBeNull();
		expect(useAuth.getState().droppedKeyNotice).toContain("password last set for alice");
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
		["is signed out", () => useAuth.getState().logout()],
	];
	const dropped = (name = "alice") => ({ pendingRecoveryKey: null, droppedKeyNotice: expect.stringContaining(`password last set for ${name}`) });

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

	it.each(ends)("drops the new recovery key when the session %s during a password change", async (_name, end) => {
		const server = serve("POST /auth/password");
		vi.mocked(unwrapDEKWithPassword).mockResolvedValueOnce(new Uint8Array(32).fill(9));
		const running = useAuth.getState().changePassword("pw", "next");
		await server.waiting();
		await end();
		const user = useAuth.getState().user;
		server.answer(jsonResponse(200, { ok: true }));
		expect(await running).toBeNull();
		expect(useAuth.getState()).toMatchObject({ user, dek: null, error: null, ...dropped() });
		expect(wiped(wrappedKey())).toBe(true);
	});

	it.each(ends)("drops the recovery key when the session %s while the first key is saved", async (_name, end) => {
		useAuth.setState({ user: null, gate: "login" });
		const server = serve("POST /auth/dek");
		const failed = expect(useAuth.getState().login("alice", "pw")).rejects.toMatchObject({ code: "account_changed" });
		await server.waiting();
		await end();
		server.answer(jsonResponse(200, { ok: true }));
		await failed;
		expect(useAuth.getState()).toMatchObject({ dek: null, ...dropped() });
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
		["the answer is empty", (server: ReturnType<typeof serve>) => server.answer({ ok: true, status: 200, text: async () => "" } as Response)],
		["the answer breaks off", (server: ReturnType<typeof serve>) => server.answer({ ok: true, status: 200, text: async () => { throw new TypeError("network error"); } } as unknown as Response)],
		["the server lost the result", (server: ReturnType<typeof serve>) => server.answer(jsonResponse(500, { error: { code: "internal", message: "commit" } }))],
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

	it("drops the recovery key of a password change that finishes during a sign-out", async () => {
		const server = serve("POST /auth/logout");
		const leaving = useAuth.getState().logout();
		await server.waiting();
		await useAuth.getState().changePassword("pw", "next");
		server.answer(jsonResponse(200, { ok: true }));
		await leaving;
		expect(useAuth.getState()).toMatchObject({ user: null, dek: null, ...dropped() });
	});

	it.each(ends)("takes a key off the screen when the session %s", async (_name, end) => {
		const server = serve("POST /auth/password");
		const running = useAuth.getState().changePassword("pw", "next");
		await server.waiting();
		server.answer(jsonResponse(200, { ok: true }));
		await running;
		expect(useAuth.getState().pendingRecoveryKey).not.toBeNull();
		await end();
		expect(useAuth.getState()).toMatchObject(dropped());
	});

	it("shows the key when the same account only got a new session", async () => {
		const server = serve("POST /auth/password");
		const running = useAuth.getState().changePassword("pw", "next");
		await server.waiting();
		setCsrfToken("csrf-a9", "tag-a9");
		server.answer(jsonResponse(200, { ok: true }));
		const issue = await running;
		expect(issue).not.toBeNull();
		expect(useAuth.getState()).toMatchObject({ user: USER_A, dek: null, pendingRecoveryKey: issue, droppedKeyNotice: null });
	});

	it.each([false, true])("says where the new password goes when only the page fails after a reset (encrypted: %s)", async (encrypted) => {
		useAuth.setState({ user: { ...USER_A, state: "reset_required" }, gate: "reset_required", encrypted });
		vi.stubGlobal("fetch", vi.fn(async (input: string) => {
			if (String(input).endsWith("/auth/me")) throw new TypeError("Failed to fetch");
			return jsonResponse(200, { ok: true });
		}));
		await expect(useAuth.getState().completeResetRequired("temp", "next")).rejects.toThrow("enter the new password there");
		const state = useAuth.getState();
		expect(state.error?.message).toContain("enter the new password there");
		if (encrypted) expect(state.pendingRecoveryKey).toBeNull();
		else expect(state.pendingRecoveryKey?.note).toBe(state.error?.message);
		expect(state.droppedKeyNotice).toBeNull();
	});

	it.each(["given", "cancelled"])("shows the key of a recovery only after the second factor (%s)", async (factor) => {
		useAuth.setState({ user: null, gate: "login", pendingMfa: null });
		vi.stubGlobal("fetch", vi.fn(async (input: string) => {
			const url = String(input);
			if (url.endsWith("/auth/login")) return jsonResponse(200, { mfa_required: true, ticket: "t" });
			if (url.includes("totp")) return jsonResponse(200, { user: USER_A, csrf_token: "csrf-a2", session_tag: "tag-a2" });
			if (url.endsWith("/auth/dek")) return jsonResponse(200, { dek_envelope: "", kdf_salt: "", kdf_params: "", recovery_envelope: "", recovery_hash: "" });
			return jsonResponse(200, { ok: true });
		}));
		await useAuth.getState().recoveryReset("alice", "AAAA", "next");
		expect(useAuth.getState()).toMatchObject({ user: null, pendingRecoveryKey: null, droppedKeyNotice: null });
		expect(useAuth.getState().pendingMfa).not.toBeNull();
		if (factor === "given") {
			await useAuth.getState().verifyMfa("123456");
			const state = useAuth.getState();
			expect(state).toMatchObject({ user: USER_A, pendingMfa: null, droppedKeyNotice: null });
			expect(state.pendingRecoveryKey).not.toBeNull();
		} else {
			useAuth.getState().cancelMfa();
			expect(useAuth.getState()).toMatchObject({ pendingMfa: null, ...dropped() });
		}
	});

	const afterRecovery = async (session: object) => {
		useAuth.setState({ user: null, gate: "login", pendingMfa: null });
		vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
			const url = String(input);
			if (url.endsWith("/auth/login") && !String(init?.body).includes("bob")) return jsonResponse(200, { mfa_required: true, ticket: "t" });
			if (url.endsWith("/auth/login") || url.endsWith("/auth/me")) return jsonResponse(200, { user: USER_B, csrf_token: "csrf-b", session_tag: "tag-b", ...session });
			if (url.endsWith("/auth/dek")) return jsonResponse(200, { dek_envelope: "", kdf_salt: "", kdf_params: "", recovery_envelope: "", recovery_hash: "" });
			return jsonResponse(200, { ok: true });
		}));
		await useAuth.getState().recoveryReset("alice", "AAAA", "next");
		expect(useAuth.getState().pendingMfa?.recovery).toBeDefined();
	};

	it("shows B the key of a recovery of B while the one of A waits for its second factor", async () => {
		await afterRecovery({});
		await useAuth.getState().recoveryReset("bob", "BBBB", "next");
		const state = useAuth.getState();
		expect(state).toMatchObject({ user: USER_B, pendingMfa: null, droppedKeyNotice: dropped().droppedKeyNotice });
		expect(state.pendingRecoveryKey).not.toBeNull();
	});

	it("says so when an encrypted account of another tab takes the place of a waiting key", async () => {
		await afterRecovery({ e2ee_mode: "e2ee" });
		await authApi.me();
		expect(useAuth.getState()).toMatchObject({ user: USER_B, encrypted: true, pendingMfa: null, ...dropped() });
	});

	it("does not leave a key on the sign-in page when the sign-in after a recovery fails", async () => {
		useAuth.setState({ user: null, gate: "login" });
		vi.stubGlobal("fetch", vi.fn(async (input: string) => {
			if (String(input).endsWith("/auth/login")) throw new TypeError("Failed to fetch");
			return jsonResponse(200, { ok: true });
		}));
		await expect(useAuth.getState().recoveryReset("alice", "AAAA", "next")).rejects.toThrow();
		expect(useAuth.getState()).toMatchObject({ user: null, ...dropped() });
	});
});
