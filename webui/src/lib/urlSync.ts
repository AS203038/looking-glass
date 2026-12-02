import { browser } from '$app/env';
import { COMMANDS, type CommandValue } from './stores/query';

export interface UrlQueryState {
	routers: string[];
	cmd: CommandValue | '';
	param: string;
}

const VALID_COMMANDS = new Set<string>(COMMANDS.map((c) => c.value));

/** Parses `#routers=...&cmd=...&param=...` (or legacy `?` query strings). */
export function parseUrlState(raw: string): UrlQueryState {
	const params = new URLSearchParams(raw.replace(/^[#?]/, ''));
	const rawRouters = params.get('routers') ?? '';
	const routers = rawRouters
		.split(',')
		.map((s) => s.trim())
		.filter(Boolean);
	const rawCmd = (params.get('cmd') ?? '').trim();
	const cmd = VALID_COMMANDS.has(rawCmd) ? (rawCmd as CommandValue) : '';
	const param = params.get('param') ?? '';
	return { routers, cmd, param };
}

/** Reads URL state from `#hash`, falling back to legacy `?search` when empty. */
export function readUrlState(loc: { hash: string; search: string }): UrlQueryState {
	const fromHash = parseUrlState(loc.hash);
	if (fromHash.routers.length > 0 || fromHash.cmd !== '' || fromHash.param !== '') {
		return fromHash;
	}
	return parseUrlState(loc.search);
}

/** Builds a shareable URL containing the selected routers, command, and parameter in the hash fragment. */
export function buildShareUrl(
	baseUrl: string,
	state: { routerNames: string[]; cmd: CommandValue | ''; param: string }
): string {
	const url = new URL(baseUrl);
	const params = new URLSearchParams(url.hash.replace(/^#/, ''));
	if (state.routerNames.length > 0) {
		params.set('routers', state.routerNames.join(','));
	} else {
		params.delete('routers');
	}
	if (state.cmd) {
		params.set('cmd', state.cmd);
	} else {
		params.delete('cmd');
	}
	if (state.param.trim()) {
		params.set('param', state.param.trim());
	} else {
		params.delete('param');
	}
	for (const key of ['routers', 'cmd', 'param']) {
		url.searchParams.delete(key);
	}
	const hash = params.toString();
	url.hash = hash ? `#${hash}` : '';
	return url.toString();
}

/** Synchronizes query state to `window.location` without creating browser history entries. */
export function syncUrlState(state: {
	routerNames: string[];
	cmd: CommandValue | '';
	param: string;
}): void {
	if (!browser || typeof window === 'undefined') return;
	const next = buildShareUrl(window.location.href, state);
	if (next !== window.location.href) {
		window.history.replaceState(window.history.state, '', next);
	}
}
