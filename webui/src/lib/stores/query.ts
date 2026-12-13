import { writable, get } from 'svelte/store';
import { create } from '@bufbuild/protobuf';
import { LookingGlassClient, Pb } from '$lib/grpc';
import { ConnectError, Code, type CallOptions } from '@connectrpc/connect';
import {
	clearSelection,
	routers as catalogueRouters,
	selectedRouters,
	selectMany
} from './routers';
import { expandDock, onRunStarted } from './sheet';
import { pushHistory, type HistoryEntry } from './history';
import { pushToast } from '$lib/toast';

export const COMMANDS = [
	{ value: 'ping', label: 'Ping', placeholder: 'IPv4 or IPv6 address' },
	{ value: 'traceroute', label: 'Traceroute', placeholder: 'IPv4 or IPv6 address' },
	{ value: 'bgp_summary', label: 'BGP Summary', placeholder: '(no parameter required)' },
	{ value: 'bgp_route', label: 'BGP Route', placeholder: 'IPv4/IPv6 prefix or address' },
	{
		value: 'bgp_community',
		label: 'BGP Community',
		placeholder: 'ASN:VALUE or GLOBAL:LOCAL1:LOCAL2'
	},
	{ value: 'bgp_aspath_regex', label: 'BGP AS-Path Regex', placeholder: '^65000_ .* _65001$' },
	{
		value: 'bgp_peer_routes',
		label: 'BGP Peer Routes',
		placeholder: 'peer_ip [received|accepted|rejected|advertised] [peer_name]'
	}
] as const;

export type CommandValue = (typeof COMMANDS)[number]['value'];

export type PeerRouteQueryTypeName = 'received' | 'accepted' | 'rejected' | 'advertised';

const PEER_ROUTE_TYPES: ReadonlySet<string> = new Set<PeerRouteQueryTypeName>([
	'received',
	'accepted',
	'rejected',
	'advertised'
]);

/** Commands that accept no parameter. */
export const COMMANDS_NO_PARAM: ReadonlyArray<CommandValue> = ['bgp_summary'];

export type ExecStatus = 'pending' | 'running' | 'done' | 'error';

export type ErrorKind = 'error' | 'timeout' | 'canceled';

/** Formats an RPC or client error into a user-facing message and category. */
export function formatRpcError(
	err: unknown,
	aborted = false
): { message: string; kind: ErrorKind } {
	if (
		aborted ||
		(err instanceof DOMException && err.name === 'AbortError') ||
		(err instanceof ConnectError && err.code === Code.Canceled)
	) {
		return { message: 'Canceled', kind: 'canceled' };
	}
	if (err instanceof ConnectError && err.code === Code.DeadlineExceeded) {
		return {
			message: err.rawMessage ? `Command timed out: ${err.rawMessage}` : 'Command timed out',
			kind: 'timeout'
		};
	}
	if (
		err instanceof ConnectError &&
		err.code === Code.Unavailable &&
		/^HTTP 504\b/i.test(err.rawMessage)
	) {
		return {
			message: 'Command timed out (upstream gateway timeout: HTTP 504)',
			kind: 'timeout'
		};
	}
	return {
		message: err instanceof Error ? err.message : String(err),
		kind: 'error'
	};
}

/** Parsed payload variants carried alongside each result. */
export type ParsedPayload =
	| { kind: 'ping'; data: Pb.PingStats }
	| { kind: 'traceroute'; data: Pb.TracerouteParsed }
	| { kind: 'bgp_summary'; data: Pb.BGPSummaryParsed }
	| { kind: 'bgp_paths'; data: Pb.BGPPaths };

export interface ExecResult {
	routerId: string;
	routerName: string;
	routerLocation: string;
	status: ExecStatus;
	timestamp: Date | null;
	/** Raw response bytes, decoded lazily for display. */
	bytes: Uint8Array | null;
	/** Populated only when status is 'error'. */
	error: string | null;
	/** Categorizes an error result for UI presentation. */
	errorKind?: ErrorKind;
	/** Original user command. */
	queryCommand: CommandValue;
	/** Original user parameter. */
	queryParameter: string;
	/** Sub-command resolved for this submission. */
	resolvedCommand: string;
	/** Structured parser payload, when the server populated one. */
	parsed: ParsedPayload | null;
	/** Server-reported parser provenance. */
	parserKind: Pb.ParserKind;
	/** Server-reported parse outcome. */
	parseStatus: Pb.ParseStatus;
	/** True if the result was served from the backend cache. */
	cached: boolean;
	/** Pagination token for subsequent BGPPeerRoutes pages. */
	nextPageToken: string;
	/** True while fetching an additional page of peer routes. */
	loadingMore: boolean;
	/** Current retry attempt count (>0 when retrying after ResourceExhausted). */
	retryAttempt: number;
	/** True when an errored/canceled run kept partial streamed data. */
	partial?: boolean;
	/** Epoch timestamp (ms) when this router execution entered running state. */
	startedAt?: number;
	/** Execution wall-clock duration (ms) once completed or failed. */
	durationMs?: number;
}

export interface LastRunMeta {
	command: CommandValue;
	parameter: string;
	routerOrder: string[];
	routers: Pb.Router[];
}

/** Default command selected when the dock initializes or resets. */
export const DEFAULT_COMMAND: CommandValue = 'bgp_route';

export const command = writable<CommandValue | ''>(DEFAULT_COMMAND);
export const parameter = writable<string>('');
/** Last submission's results, keyed by routerId.toString(). */
export const results = writable<Record<string, ExecResult>>({});
/** Metadata describing the most recent run, decoupled from subsequent picker edits. */
export const lastRun = writable<LastRunMeta | null>(null);
/** Whether at least one submission has happened in this session. */
export const hasRun = writable<boolean>(false);
/** Whether a submission is currently in flight. */
export const isRunning = writable<boolean>(false);

let activeRunId = 0;
let activeController: AbortController | null = null;
const routerControllers = new Map<string, AbortController>();

/** Parses a `bgp_peer_routes` parameter string into structured fields. */
export function parsePeerRoutesParam(param: string): {
	peerIp: string;
	queryType: PeerRouteQueryTypeName;
	peerName: string;
} {
	const parts = param.trim().split(/\s+/).filter(Boolean);
	if (parts.length === 0) {
		return { peerIp: '', queryType: 'received', peerName: '' };
	}

	let peerIp = '';
	let queryType: PeerRouteQueryTypeName = 'received';
	let peerName = '';

	const first = parts[0];
	let idx = 1;
	if (first.startsWith('name=')) {
		peerName = first.slice('name='.length);
	} else {
		peerIp = first;
	}

	if (parts[idx] && PEER_ROUTE_TYPES.has(parts[idx].toLowerCase())) {
		queryType = parts[idx].toLowerCase() as PeerRouteQueryTypeName;
		idx++;
	} else if (parts[idx] && !peerName) {
		peerName = parts.slice(idx).join(' ');
		idx = parts.length;
	}

	if (idx < parts.length && !peerName) {
		peerName = parts.slice(idx).join(' ');
	}

	return { peerIp, queryType, peerName };
}

/** Formats structured `bgp_peer_routes` fields into a canonical parameter string. */
export function formatPeerRoutesParam(
	peerIp: string,
	queryType: PeerRouteQueryTypeName,
	peerName: string
): string {
	const ip = peerIp.trim();
	const name = peerName.trim();
	if (!ip && !name) return '';
	if (!ip && name) {
		return `name=${name} ${queryType}`;
	}
	return name ? `${ip} ${queryType} ${name}` : `${ip} ${queryType}`;
}

function toPeerRouteQueryType(typeStr: PeerRouteQueryTypeName): Pb.PeerRouteQueryType {
	switch (typeStr) {
		case 'received':
			return Pb.PeerRouteQueryType.RECEIVED;
		case 'accepted':
			return Pb.PeerRouteQueryType.ACCEPTED;
		case 'rejected':
			return Pb.PeerRouteQueryType.REJECTED;
		case 'advertised':
			return Pb.PeerRouteQueryType.ADVERTISED;
	}
}

/** Returns the resolved subcommand, auto-detecting standard vs large community. */
export function resolveCommand(cmd: CommandValue, param: string): string {
	if (cmd === 'bgp_community') {
		const parts = param.split(':');
		if (parts.length === 2) return 'bgp_community';
		if (parts.length === 3) return 'bgp_large_community';
	}
	return cmd;
}

/** Narrows an operation response into a [ParsedPayload], or null when unavailable. */
function pickParsed(
	cmd: CommandValue,
	res:
		| Pb.PingResponse
		| Pb.TracerouteResponse
		| Pb.BGPSummaryResponse
		| Pb.BGPRouteResponse
		| Pb.BGPCommunityResponse
		| Pb.BGPLargeCommunityResponse
		| Pb.BGPASPathResponse
		| Pb.BGPPeerRoutesResponse
): ParsedPayload | null {
	const ok = (res as { parseStatus?: Pb.ParseStatus }).parseStatus === Pb.ParseStatus.OK;
	if (!ok) return null;
	switch (cmd) {
		case 'ping': {
			const d = (res as Pb.PingResponse).parsed;
			return d ? { kind: 'ping', data: d } : null;
		}
		case 'traceroute': {
			const d = (res as Pb.TracerouteResponse).parsed;
			return d ? { kind: 'traceroute', data: d } : null;
		}
		case 'bgp_summary': {
			const d = (res as Pb.BGPSummaryResponse).parsed;
			return d ? { kind: 'bgp_summary', data: d } : null;
		}
		case 'bgp_route':
		case 'bgp_community':
		case 'bgp_aspath_regex':
		case 'bgp_peer_routes': {
			const d = (
				res as
					| Pb.BGPRouteResponse
					| Pb.BGPCommunityResponse
					| Pb.BGPLargeCommunityResponse
					| Pb.BGPASPathResponse
					| Pb.BGPPeerRoutesResponse
			).parsed;
			return d ? { kind: 'bgp_paths', data: d } : null;
		}
	}
}

const MAX_RETRIES = 5;

function sleepWithAbort(ms: number, signal?: AbortSignal): Promise<void> {
	if (signal?.aborted) {
		return Promise.reject(new DOMException('Aborted', 'AbortError'));
	}
	return new Promise((resolve, reject) => {
		const onAbort = () => {
			clearTimeout(timer);
			reject(new DOMException('Aborted', 'AbortError'));
		};
		const timer = setTimeout(() => {
			signal?.removeEventListener('abort', onAbort);
			resolve();
		}, ms);
		signal?.addEventListener('abort', onAbort, { once: true });
	});
}

async function callWithRetry<T>(
	fn: () => Promise<T>,
	signal?: AbortSignal,
	onRetry?: (attempt: number) => void
): Promise<T> {
	let backoff = 100;
	const maxBackoff = 5000;
	let attempt = 0;

	while (true) {
		if (signal?.aborted) {
			throw new DOMException('Aborted', 'AbortError');
		}
		try {
			return await fn();
		} catch (err) {
			if (signal?.aborted) {
				throw new DOMException('Aborted', 'AbortError');
			}
			if (
				err instanceof ConnectError &&
				err.code === Code.ResourceExhausted &&
				attempt < MAX_RETRIES
			) {
				attempt++;
				onRetry?.(attempt);
				const jitter = Math.random() * backoff * 0.3;
				const waitMs = Math.min(maxBackoff, Math.round(backoff + jitter));
				console.warn(`Resource exhausted, retry ${attempt}/${MAX_RETRIES} in ${waitMs}ms...`);
				await sleepWithAbort(waitMs, signal);
				backoff = Math.min(maxBackoff, backoff * 2);
				continue;
			}
			throw err;
		}
	}
}

function concatChunks(chunks: Uint8Array[], totalLen: number): Uint8Array {
	if (chunks.length === 0 || totalLen === 0) return new Uint8Array(0);
	if (chunks.length === 1) return chunks[0];
	const out = new Uint8Array(totalLen);
	let offset = 0;
	for (const c of chunks) {
		out.set(c, offset);
		offset += c.byteLength;
	}
	return out;
}

const STREAM_PAGE_LIMIT = 50;
const MAX_RAW_BYTES = 4 * 1024 * 1024;
const LIVE_RAW_CONCAT_LIMIT = 256 * 1024;
const LARGE_STREAM_ROW_THRESHOLD = 500;
const LARGE_STREAM_FLUSH_MS = 150;
const HUGE_STREAM_ROW_THRESHOLD = 50_000;
const HUGE_STREAM_FLUSH_MS = 500;
const MASSIVE_STREAM_ROW_THRESHOLD = 200_000;
const MASSIVE_STREAM_FLUSH_MS = 1000;
const RAW_TRUNCATED_NOTICE = new TextEncoder().encode(
	'\n... [raw output truncated at 4 MiB in browser; structured rows continue streaming]\n'
);

function tsToDate(ts?: { seconds?: bigint } | null): Date {
	const tsSeconds = ts?.seconds ? Number(ts.seconds) : Date.now() / 1000;
	return new Date(tsSeconds * 1000);
}

async function consumeStreamWithRetry<T>(
	openStream: () => AsyncIterable<T>,
	onMessage: (msg: T) => void,
	signal?: AbortSignal,
	onRetry?: (attempt: number) => void
): Promise<void> {
	let backoff = 100;
	const maxBackoff = 5000;
	let attempt = 0;

	while (true) {
		if (signal?.aborted) {
			throw new DOMException('Aborted', 'AbortError');
		}
		let receivedAny = false;
		try {
			for await (const msg of openStream()) {
				receivedAny = true;
				onMessage(msg);
			}
			return;
		} catch (err) {
			if (signal?.aborted) {
				throw new DOMException('Aborted', 'AbortError');
			}
			if (
				!receivedAny &&
				err instanceof ConnectError &&
				err.code === Code.ResourceExhausted &&
				attempt < MAX_RETRIES
			) {
				attempt++;
				onRetry?.(attempt);
				const jitter = Math.random() * backoff * 0.3;
				const waitMs = Math.min(maxBackoff, Math.round(backoff + jitter));
				console.warn(`Resource exhausted, retry ${attempt}/${MAX_RETRIES} in ${waitMs}ms...`);
				await sleepWithAbort(waitMs, signal);
				backoff = Math.min(maxBackoff, backoff * 2);
				continue;
			}
			throw err;
		}
	}
}

function makeSeedResult(router: Pb.Router, cmd: CommandValue, param: string): ExecResult {
	return {
		routerId: router.id.toString(),
		routerName: router.name,
		routerLocation: router.location ?? '',
		status: 'pending',
		timestamp: null,
		bytes: null,
		error: null,
		queryCommand: cmd,
		queryParameter: param,
		resolvedCommand: resolveCommand(cmd, param),
		parsed: null,
		parserKind: Pb.ParserKind.UNSPECIFIED,
		parseStatus: Pb.ParseStatus.DISABLED,
		cached: false,
		nextPageToken: '',
		loadingMore: false,
		retryAttempt: 0
	};
}

async function runOne(
	runId: number,
	router: Pb.Router,
	cmd: CommandValue,
	param: string,
	signal: AbortSignal
): Promise<ExecResult> {
	const key = router.id.toString();
	const base: ExecResult = {
		...makeSeedResult(router, cmd, param),
		status: 'running',
		startedAt: Date.now()
	};
	if (runId === activeRunId) {
		results.update((r) => ({ ...r, [key]: base }));
	}

	const client = LookingGlassClient();
	let isCached = false;
	const callOptions: CallOptions = {
		signal,
		onHeader: (headers: Headers) => {
			if (headers.get('x-cache') === 'HIT') {
				isCached = true;
			}
		}
	};

	const onRetry = (attempt: number) => {
		if (runId !== activeRunId) return;
		results.update((r) => {
			const cur = r[key];
			if (!cur) return r;
			return { ...r, [key]: { ...cur, retryAttempt: attempt } };
		});
	};

	const runUnaryFallback = async (): Promise<ExecResult> => {
		const res = await callWithRetry(
			async () => {
				switch (cmd) {
					case 'ping':
						return await client.ping({ routerId: router.id, target: param }, callOptions);
					case 'traceroute':
						return await client.traceroute({ routerId: router.id, target: param }, callOptions);
					case 'bgp_summary':
						return await client.bGPSummary({ routerId: router.id }, callOptions);
					case 'bgp_route':
						return await client.bGPRoute({ routerId: router.id, target: param }, callOptions);
					case 'bgp_community': {
						const parts = param.split(':');
						if (parts.length === 2) {
							return await client.bGPCommunity(
								{
									routerId: router.id,
									community: { asn: parseInt(parts[0], 10), value: parseInt(parts[1], 10) }
								},
								callOptions
							);
						} else if (parts.length === 3) {
							return await client.bGPLargeCommunity(
								{
									routerId: router.id,
									community: {
										globalAdmin: parseInt(parts[0], 10),
										localData1: parseInt(parts[1], 10),
										localData2: parseInt(parts[2], 10)
									}
								},
								callOptions
							);
						} else {
							throw new Error(
								`Invalid community "${param}": expected ASN:VALUE or GLOBAL:LOCAL1:LOCAL2`
							);
						}
					}
					case 'bgp_aspath_regex':
						return await client.bGPASPath({ routerId: router.id, pattern: param }, callOptions);
					case 'bgp_peer_routes': {
						const { peerIp, queryType, peerName } = parsePeerRoutesParam(param);
						return await client.bGPPeerRoutes(
							{
								routerId: router.id,
								peerIp,
								peerName,
								queryType: toPeerRouteQueryType(queryType)
							},
							callOptions
						);
					}
					default:
						throw new Error(`Unknown command: ${cmd}`);
				}
			},
			signal,
			onRetry
		);

		const nextPageToken =
			cmd === 'bgp_peer_routes' ? ((res as Pb.BGPPeerRoutesResponse).nextPageToken ?? '') : '';
		const done: ExecResult = {
			...base,
			status: 'done',
			bytes: res.result,
			timestamp: tsToDate(res.timestamp),
			parsed: pickParsed(cmd, res),
			parserKind: (res as { parserKind?: Pb.ParserKind }).parserKind ?? Pb.ParserKind.UNSPECIFIED,
			parseStatus: (res as { parseStatus?: Pb.ParseStatus }).parseStatus ?? Pb.ParseStatus.DISABLED,
			cached: isCached,
			nextPageToken,
			retryAttempt: 0,
			durationMs: base.startedAt != null ? Math.max(0, Date.now() - base.startedAt) : undefined
		};
		if (runId === activeRunId) {
			results.update((r) => ({ ...r, [key]: done }));
		}
		return done;
	};

	const rawChunks: Uint8Array[] = [];
	let rawLen = 0;
	let rawDirty = false;
	let rawTruncated = false;
	let accumBytes: Uint8Array | null = null;
	let accumParsed: ParsedPayload | null = null;
	const livePathsData = create(Pb.BGPPathsSchema);
	const livePeersData = create(Pb.BGPSummaryParsedSchema);
	const liveTracerouteData = create(Pb.TracerouteParsedSchema);
	const accumPaths: Pb.BGPPath[] = [];
	const accumCommunityMeta: Record<string, Pb.BGPCommunityMeta> = {};
	const accumPeers: Pb.BGPPeer[] = [];
	const accumHops: Pb.TracerouteHop[] = [];
	let pendingPathUpdate = false;
	let pendingPeerUpdate = false;
	let pendingHopUpdate = false;
	let pendingPingStats: Pb.PingStats | null = null;
	let finalTimestamp: Date | null = null;
	let finalParserKind: Pb.ParserKind = Pb.ParserKind.UNSPECIFIED;
	let finalParseStatus: Pb.ParseStatus = Pb.ParseStatus.DISABLED;
	let finalNextPageToken = '';

	let rafId: number | null = null;
	let liveTimerId: ReturnType<typeof setTimeout> | null = null;
	let hasFlushedLive = false;
	let hasFlushedStructured = false;
	let liveScheduled = false;

	/** Merges an incremental TracerouteHop update into the accumulated hops slice. */
	const appendTracerouteHop = (hop: Pb.TracerouteHop) => {
		const lastIdx = accumHops.length - 1;
		if (hop.ttl !== 0 && lastIdx >= 0 && accumHops[lastIdx].ttl === hop.ttl) {
			const last = accumHops[lastIdx];
			accumHops[lastIdx] = {
				...last,
				probes: [...last.probes, ...hop.probes]
			};
		} else {
			accumHops.push(hop);
		}
		pendingHopUpdate = true;
	};

	const pushChunk = (chunk: Uint8Array) => {
		if (chunk.byteLength === 0 || rawTruncated) return;
		const remaining = MAX_RAW_BYTES - rawLen;
		if (remaining <= 0) {
			rawChunks.push(RAW_TRUNCATED_NOTICE);
			rawLen += RAW_TRUNCATED_NOTICE.byteLength;
			rawTruncated = true;
			rawDirty = true;
			return;
		}
		if (chunk.byteLength > remaining) {
			rawChunks.push(chunk.subarray(0, remaining), RAW_TRUNCATED_NOTICE);
			rawLen += remaining + RAW_TRUNCATED_NOTICE.byteLength;
			rawTruncated = true;
		} else {
			rawChunks.push(chunk);
			rawLen += chunk.byteLength;
		}
		rawDirty = true;
	};

	const applyPendingToAccum = () => {
		if (pendingPingStats != null) {
			hasFlushedStructured = true;
			accumParsed = {
				kind: 'ping',
				data: pendingPingStats
			};
			pendingPingStats = null;
		}
		if (pendingHopUpdate) {
			hasFlushedStructured = true;
			accumParsed = {
				kind: 'traceroute',
				data: { ...liveTracerouteData, hops: [...accumHops] }
			};
			pendingHopUpdate = false;
		}
		if (pendingPathUpdate) {
			hasFlushedStructured = true;
			accumParsed = {
				kind: 'bgp_paths',
				data: {
					...livePathsData,
					paths: accumPaths.slice(),
					communityMetadata: { ...accumCommunityMeta }
				}
			};
			pendingPathUpdate = false;
		}
		if (pendingPeerUpdate) {
			hasFlushedStructured = true;
			accumParsed = {
				kind: 'bgp_summary',
				data: { ...livePeersData, peers: accumPeers.slice() }
			};
			pendingPeerUpdate = false;
		}
	};

	const flushLive = () => {
		liveScheduled = false;
		rafId = null;
		liveTimerId = null;
		if (runId !== activeRunId) return;
		hasFlushedLive = true;
		applyPendingToAccum();
		if (rawDirty) {
			if (accumParsed == null || rawLen <= LIVE_RAW_CONCAT_LIMIT) {
				accumBytes = concatChunks(rawChunks, rawLen);
			}
			rawDirty = false;
		}
		results.update((r) => {
			const cur = r[key];
			if (!cur) return r;
			return {
				...r,
				[key]: {
					...cur,
					bytes: accumBytes,
					parsed: accumParsed,
					parserKind: finalParserKind,
					parseStatus: accumParsed ? Pb.ParseStatus.OK : cur.parseStatus,
					cached: isCached,
					retryAttempt: 0
				}
			};
		});
	};

	const scheduleLivePush = () => {
		const firstStructured =
			(pendingPathUpdate || pendingPeerUpdate || pendingHopUpdate || pendingPingStats !== null) &&
			!hasFlushedStructured;
		if (!hasFlushedLive || firstStructured || typeof requestAnimationFrame !== 'function') {
			cancelLivePush();
			flushLive();
			return;
		}
		if (liveScheduled) return;
		liveScheduled = true;
		const rowCount = Math.max(accumPaths.length, accumPeers.length);
		if (rowCount > MASSIVE_STREAM_ROW_THRESHOLD) {
			liveTimerId = setTimeout(() => flushLive(), MASSIVE_STREAM_FLUSH_MS);
		} else if (rowCount > HUGE_STREAM_ROW_THRESHOLD) {
			liveTimerId = setTimeout(() => flushLive(), HUGE_STREAM_FLUSH_MS);
		} else if (rowCount > LARGE_STREAM_ROW_THRESHOLD || rawLen > LIVE_RAW_CONCAT_LIMIT) {
			liveTimerId = setTimeout(() => flushLive(), LARGE_STREAM_FLUSH_MS);
		} else {
			rafId = requestAnimationFrame(() => flushLive());
		}
	};

	const cancelLivePush = () => {
		liveScheduled = false;
		if (rafId !== null && typeof cancelAnimationFrame === 'function') {
			cancelAnimationFrame(rafId);
			rafId = null;
		}
		if (liveTimerId !== null) {
			clearTimeout(liveTimerId);
			liveTimerId = null;
		}
	};

	const handlePathEvent = (
		ev:
			| { case: 'chunk'; value: Uint8Array }
			| { case: 'paths'; value: Pb.BGPPaths }
			| { case: 'complete'; value: Pb.StreamComplete }
			| { case: undefined; value?: undefined }
	) => {
		if (ev.case === 'chunk') {
			pushChunk(ev.value);
			scheduleLivePush();
		} else if (ev.case === 'paths') {
			accumPaths.push(...ev.value.paths);
			if (ev.value.communityMetadata) {
				Object.assign(accumCommunityMeta, ev.value.communityMetadata);
			}
			pendingPathUpdate = true;
			scheduleLivePush();
		} else if (ev.case === 'complete') {
			finalTimestamp = tsToDate(ev.value.timestamp);
			finalParserKind = ev.value.parserKind;
			finalParseStatus = ev.value.parseStatus;
			finalNextPageToken = ev.value.nextPageToken ?? '';
		}
	};

	try {
		try {
			switch (cmd) {
				case 'ping':
					await consumeStreamWithRetry(
						() =>
							client.pingStream(
								{ routerId: router.id, target: param, mode: Pb.StreamMode.PREFER_STRUCTURED },
								callOptions
							),
						(msg) => {
							if (msg.event.case === 'chunk') {
								pushChunk(msg.event.value);
								scheduleLivePush();
							} else if (msg.event.case === 'stats') {
								pendingPingStats = msg.event.value;
								scheduleLivePush();
							} else if (msg.event.case === 'complete') {
								const c = msg.event.value;
								finalTimestamp = tsToDate(c.timestamp);
								finalParserKind = c.parserKind;
								finalParseStatus = c.parseStatus;
								accumParsed =
									c.parseStatus === Pb.ParseStatus.OK && c.parsed
										? { kind: 'ping', data: c.parsed }
										: null;
							}
						},
						signal,
						onRetry
					);
					break;

				case 'traceroute':
					await consumeStreamWithRetry(
						() =>
							client.tracerouteStream(
								{ routerId: router.id, target: param, mode: Pb.StreamMode.PREFER_STRUCTURED },
								callOptions
							),
						(msg) => {
							if (msg.event.case === 'chunk') {
								pushChunk(msg.event.value);
								scheduleLivePush();
							} else if (msg.event.case === 'hop') {
								appendTracerouteHop(msg.event.value);
								scheduleLivePush();
							} else if (msg.event.case === 'complete') {
								const c = msg.event.value;
								finalTimestamp = tsToDate(c.timestamp);
								finalParserKind = c.parserKind;
								finalParseStatus = c.parseStatus;
								accumParsed =
									c.parseStatus === Pb.ParseStatus.OK && c.parsed
										? { kind: 'traceroute', data: c.parsed }
										: null;
							}
						},
						signal,
						onRetry
					);
					break;

				case 'bgp_summary':
					await consumeStreamWithRetry(
						() =>
							client.bGPSummaryStream(
								{ routerId: router.id, mode: Pb.StreamMode.PREFER_STRUCTURED },
								callOptions
							),
						(msg) => {
							if (msg.event.case === 'chunk') {
								pushChunk(msg.event.value);
								scheduleLivePush();
							} else if (msg.event.case === 'peers') {
								accumPeers.push(...msg.event.value.peers);
								pendingPeerUpdate = true;
								scheduleLivePush();
							} else if (msg.event.case === 'complete') {
								const c = msg.event.value;
								finalTimestamp = tsToDate(c.timestamp);
								finalParserKind = c.parserKind;
								finalParseStatus = c.parseStatus;
								accumParsed =
									c.parseStatus === Pb.ParseStatus.OK
										? {
												kind: 'bgp_summary',
												data: {
													...livePeersData,
													localAsn: c.localAsn,
													routerId: c.routerId,
													peers: accumPeers
												}
											}
										: null;
							}
						},
						signal,
						onRetry
					);
					break;

				case 'bgp_route':
					await consumeStreamWithRetry(
						() =>
							client.bGPRouteStream(
								{ routerId: router.id, target: param, mode: Pb.StreamMode.PREFER_STRUCTURED },
								callOptions
							),
						(msg) => handlePathEvent(msg.event),
						signal,
						onRetry
					);
					break;

				case 'bgp_community': {
					const parts = param.split(':');
					if (parts.length === 2) {
						await consumeStreamWithRetry(
							() =>
								client.bGPCommunityStream(
									{
										routerId: router.id,
										community: { asn: parseInt(parts[0], 10), value: parseInt(parts[1], 10) },
										mode: Pb.StreamMode.PREFER_STRUCTURED
									},
									callOptions
								),
							(msg) => handlePathEvent(msg.event),
							signal,
							onRetry
						);
					} else if (parts.length === 3) {
						await consumeStreamWithRetry(
							() =>
								client.bGPLargeCommunityStream(
									{
										routerId: router.id,
										community: {
											globalAdmin: parseInt(parts[0], 10),
											localData1: parseInt(parts[1], 10),
											localData2: parseInt(parts[2], 10)
										},
										mode: Pb.StreamMode.PREFER_STRUCTURED
									},
									callOptions
								),
							(msg) => handlePathEvent(msg.event),
							signal,
							onRetry
						);
					} else {
						throw new Error(
							`Invalid community "${param}": expected ASN:VALUE or GLOBAL:LOCAL1:LOCAL2`
						);
					}
					break;
				}

				case 'bgp_aspath_regex':
					await consumeStreamWithRetry(
						() =>
							client.bGPASPathStream(
								{ routerId: router.id, pattern: param, mode: Pb.StreamMode.PREFER_STRUCTURED },
								callOptions
							),
						(msg) => handlePathEvent(msg.event),
						signal,
						onRetry
					);
					break;

				case 'bgp_peer_routes': {
					const { peerIp, queryType, peerName } = parsePeerRoutesParam(param);
					await consumeStreamWithRetry(
						() =>
							client.bGPPeerRoutesStream(
								{
									routerId: router.id,
									peerIp,
									peerName,
									queryType: toPeerRouteQueryType(queryType),
									limit: STREAM_PAGE_LIMIT,
									mode: Pb.StreamMode.PREFER_STRUCTURED
								},
								callOptions
							),
						(msg) => handlePathEvent(msg.event),
						signal,
						onRetry
					);
					break;
				}

				default:
					throw new Error(`Unknown command: ${cmd}`);
			}
		} catch (streamErr) {
			if (
				rawLen === 0 &&
				accumPaths.length === 0 &&
				accumPeers.length === 0 &&
				accumHops.length === 0 &&
				pendingPingStats === null &&
				accumParsed === null &&
				streamErr instanceof ConnectError &&
				streamErr.code === Code.Unimplemented
			) {
				cancelLivePush();
				return await runUnaryFallback();
			}
			throw streamErr;
		} finally {
			cancelLivePush();
		}

		if (
			(cmd === 'bgp_route' ||
				cmd === 'bgp_community' ||
				cmd === 'bgp_aspath_regex' ||
				cmd === 'bgp_peer_routes') &&
			(finalParseStatus as Pb.ParseStatus) !== Pb.ParseStatus.OK
		) {
			accumParsed = null;
		} else if (
			(cmd === 'bgp_route' ||
				cmd === 'bgp_community' ||
				cmd === 'bgp_aspath_regex' ||
				cmd === 'bgp_peer_routes') &&
			pendingPathUpdate
		) {
			accumParsed = {
				kind: 'bgp_paths',
				data: {
					...livePathsData,
					paths: accumPaths,
					communityMetadata: { ...accumCommunityMeta }
				}
			};
		}

		const done: ExecResult = {
			...base,
			status: 'done',
			bytes: concatChunks(rawChunks, rawLen),
			timestamp: finalTimestamp ?? new Date(),
			parsed: accumParsed,
			parserKind: finalParserKind,
			parseStatus: finalParseStatus,
			cached: isCached,
			nextPageToken: finalNextPageToken,
			retryAttempt: 0,
			durationMs: base.startedAt != null ? Math.max(0, Date.now() - base.startedAt) : undefined
		};
		if (runId === activeRunId) {
			results.update((r) => ({ ...r, [key]: done }));
		}
		return done;
	} catch (err) {
		applyPendingToAccum();
		const partialBytes = rawLen > 0 ? concatChunks(rawChunks, rawLen) : null;
		const hasPartial = accumParsed != null || (partialBytes != null && partialBytes.byteLength > 0);
		const { message, kind } = formatRpcError(err, signal.aborted);
		const failed: ExecResult = {
			...base,
			status: 'error',
			bytes: partialBytes,
			parsed: accumParsed,
			parserKind: finalParserKind,
			parseStatus: accumParsed != null ? Pb.ParseStatus.OK : finalParseStatus,
			partial: hasPartial,
			cached: isCached,
			error: message,
			errorKind: kind,
			timestamp: finalTimestamp ?? new Date(),
			retryAttempt: 0,
			durationMs: base.startedAt != null ? Math.max(0, Date.now() - base.startedAt) : undefined
		};
		if (runId === activeRunId) {
			results.update((r) => ({ ...r, [key]: failed }));
		}
		if (kind !== 'canceled') {
			console.error(`[${router.name}] ${cmd} failed:`, err);
		}
		return failed;
	} finally {
		if (runId === activeRunId) {
			routerControllers.delete(key);
		}
	}
}

/** Cancels a single router's in-flight execution without aborting sibling routers. */
export function cancelRouter(routerId: string) {
	const ctrl = routerControllers.get(routerId);
	if (ctrl) {
		ctrl.abort();
		routerControllers.delete(routerId);
	}
}

/** Cancels the currently active query execution, if any. */
export function cancelRun() {
	if (activeController) {
		activeController.abort();
		activeController = null;
	}
	for (const ctrl of routerControllers.values()) {
		ctrl.abort();
	}
	routerControllers.clear();
	isRunning.set(false);
}

/** Executes cmd and param against an explicit list of routers. */
export async function runWithRouters(cmd: CommandValue, param: string, routers: Pb.Router[]) {
	if (routers.length === 0 || !cmd) return;
	if (!COMMANDS_NO_PARAM.includes(cmd) && !param) return;

	if (activeController) {
		activeController.abort();
	}
	routerControllers.clear();
	const controller = new AbortController();
	activeController = controller;
	const runId = ++activeRunId;

	hasRun.set(true);
	isRunning.set(true);
	lastRun.set({
		command: cmd,
		parameter: param,
		routerOrder: routers.map((r) => r.id.toString()),
		routers
	});
	onRunStarted();

	const seed: Record<string, ExecResult> = {};
	for (const r of routers) {
		seed[r.id.toString()] = makeSeedResult(r, cmd, param);
	}
	results.set(seed);

	await Promise.all(
		routers.map((r) => {
			const rc = new AbortController();
			routerControllers.set(r.id.toString(), rc);
			controller.signal.addEventListener('abort', () => rc.abort(), { once: true });
			return runOne(runId, r, cmd, param, rc.signal);
		})
	);

	if (runId === activeRunId) {
		isRunning.set(false);
		activeController = null;
		routerControllers.clear();
		pushHistory(cmd, param, routers, get(results));
	}
}

/** Submits the current command and parameter against the selected routers. */
export async function run(cmd: CommandValue, param: string) {
	const routers = get(selectedRouters);
	return runWithRouters(cmd, param, routers);
}

/** Re-executes the last run against the same routers. */
export async function rerunLast() {
	const prev = get(lastRun);
	if (!prev) return;
	return runWithRouters(prev.command, prev.parameter, prev.routers);
}

/** Re-executes the last run against a single router without disturbing sibling cards. */
export async function rerunRouter(routerId: string) {
	const prev = get(lastRun);
	if (!prev) return;
	const router =
		prev.routers.find((r) => r.id.toString() === routerId) ??
		get(catalogueRouters).find((r) => r.id.toString() === routerId);
	if (!router) return;

	cancelRouter(routerId);
	const runId = activeRunId;
	const rc = new AbortController();
	routerControllers.set(routerId, rc);
	isRunning.set(true);

	try {
		await runOne(runId, router, prev.command, prev.parameter, rc.signal);
	} finally {
		if (runId === activeRunId) {
			routerControllers.delete(routerId);
			if (routerControllers.size === 0) {
				isRunning.set(false);
				pushHistory(prev.command, prev.parameter, prev.routers, get(results));
			}
		}
	}
}

/** Fetches the next page of `bgp_peer_routes` for the given router and appends its paths. */
export async function loadMorePeerRoutes(routerId: string) {
	const current = get(results)[routerId];
	if (
		!current ||
		current.queryCommand !== 'bgp_peer_routes' ||
		!current.nextPageToken ||
		current.loadingMore
	) {
		return;
	}

	results.update((r) => {
		const cur = r[routerId];
		if (!cur) return r;
		return { ...r, [routerId]: { ...cur, loadingMore: true } };
	});

	try {
		const client = LookingGlassClient();
		const { peerIp, queryType, peerName } = parsePeerRoutesParam(current.queryParameter);

		let nextPaths: Pb.BGPPath[] = [];
		let nextMeta: Record<string, Pb.BGPCommunityMeta> = {};
		const nextChunks: Uint8Array[] = [];
		let nextByteLen = 0;
		let nextBytes: Uint8Array | null = null;
		let nextToken = '';
		let parseStatus: Pb.ParseStatus = Pb.ParseStatus.DISABLED;

		try {
			await consumeStreamWithRetry(
				() =>
					client.bGPPeerRoutesStream({
						routerId: BigInt(current.routerId),
						peerIp,
						peerName,
						queryType: toPeerRouteQueryType(queryType),
						limit: STREAM_PAGE_LIMIT,
						pageToken: current.nextPageToken,
						mode: Pb.StreamMode.PREFER_STRUCTURED
					}),
				(msg) => {
					if (msg.event.case === 'chunk') {
						if (msg.event.value.byteLength > 0) {
							nextChunks.push(msg.event.value);
							nextByteLen += msg.event.value.byteLength;
						}
					} else if (msg.event.case === 'paths') {
						nextPaths.push(...msg.event.value.paths);
						if (msg.event.value.communityMetadata) {
							Object.assign(nextMeta, msg.event.value.communityMetadata);
						}
					} else if (msg.event.case === 'complete') {
						parseStatus = msg.event.value.parseStatus;
						nextToken = msg.event.value.nextPageToken ?? '';
					}
				}
			);
			nextBytes = nextByteLen > 0 ? concatChunks(nextChunks, nextByteLen) : null;
		} catch (streamErr) {
			if (
				nextByteLen === 0 &&
				nextPaths.length === 0 &&
				streamErr instanceof ConnectError &&
				streamErr.code === Code.Unimplemented
			) {
				const res = await client.bGPPeerRoutes({
					routerId: BigInt(current.routerId),
					peerIp,
					peerName,
					queryType: toPeerRouteQueryType(queryType),
					pageToken: current.nextPageToken
				});
				nextBytes = res.result;
				nextPaths = res.parsed?.paths ?? [];
				nextMeta = res.parsed?.communityMetadata ?? {};
				nextToken = res.nextPageToken ?? '';
				parseStatus = res.parseStatus;
			} else {
				throw streamErr;
			}
		}

		results.update((r) => {
			const cur = r[routerId];
			if (!cur) return r;

			const prevPaths = cur.parsed?.kind === 'bgp_paths' ? (cur.parsed.data.paths ?? []) : [];
			const mergedMeta: Record<string, Pb.BGPCommunityMeta> =
				cur.parsed?.kind === 'bgp_paths'
					? {
							...(cur.parsed.data.communityMetadata ?? {}),
							...nextMeta
						}
					: nextMeta;
			const mergedParsed: ParsedPayload | null =
				cur.parsed?.kind === 'bgp_paths'
					? {
							kind: 'bgp_paths',
							data: {
								...cur.parsed.data,
								paths: [...prevPaths, ...nextPaths],
								communityMetadata: mergedMeta
							}
						}
					: parseStatus === Pb.ParseStatus.OK
						? {
								kind: 'bgp_paths',
								data: create(Pb.BGPPathsSchema, {
									paths: nextPaths,
									communityMetadata: mergedMeta
								})
							}
						: null;

			let mergedBytes = cur.bytes;
			if (nextBytes && nextBytes.byteLength > 0) {
				if (!cur.bytes || cur.bytes.byteLength === 0) {
					mergedBytes = nextBytes;
				} else {
					const combined = new Uint8Array(cur.bytes.byteLength + 1 + nextBytes.byteLength);
					combined.set(cur.bytes, 0);
					combined[cur.bytes.byteLength] = 10;
					combined.set(nextBytes, cur.bytes.byteLength + 1);
					mergedBytes = combined;
				}
			}

			return {
				...r,
				[routerId]: {
					...cur,
					bytes: mergedBytes,
					parsed: mergedParsed,
					nextPageToken: nextToken,
					loadingMore: false
				}
			};
		});
	} catch (err) {
		const { message, kind } = formatRpcError(err);
		pushToast({
			kind: 'error',
			title: kind === 'timeout' ? 'Command timed out' : 'Could not load more routes',
			message
		});
		results.update((r) => {
			const cur = r[routerId];
			if (!cur) return r;
			return { ...r, [routerId]: { ...cur, loadingMore: false } };
		});
	}
}

/** Restores a past history entry into the command dock and results sheet. */
export function restoreHistoryEntry(entry: HistoryEntry) {
	cancelRun();
	activeRunId++;
	command.set(entry.command);
	parameter.set(entry.parameter);
	const restored: Record<string, ExecResult> = {};
	for (const [k, v] of Object.entries(entry.results)) {
		restored[k] = {
			...v,
			nextPageToken: v.nextPageToken ?? '',
			loadingMore: false,
			retryAttempt: 0
		};
	}
	results.set(restored);
	lastRun.set({
		command: entry.command,
		parameter: entry.parameter,
		routerOrder: entry.routers.map((r) => r.id.toString()),
		routers: entry.routers
	});
	hasRun.set(true);
	onRunStarted();
}

/** Pre-fills the command dock from an interactive table pivot action (or runs immediately when execute=true). */
export function pivotQuery(opts: {
	command: CommandValue;
	parameter: string;
	selectRouterId?: string;
	execute?: boolean;
}) {
	command.set(opts.command);
	parameter.set(opts.parameter);
	if (opts.selectRouterId) {
		const targetId = BigInt(opts.selectRouterId);
		const exists = get(catalogueRouters).some(
			(r) => r.id === targetId && r.health?.healthy === true
		);
		if (exists) {
			clearSelection();
			selectMany([targetId]);
		}
	}
	const hasSelection = get(selectedRouters).length > 0;
	if (opts.execute && hasSelection) {
		void run(opts.command, opts.parameter);
		return;
	}
	expandDock();
	if (typeof document !== 'undefined') {
		requestAnimationFrame(() => {
			if (opts.command === 'bgp_peer_routes') {
				document.getElementById('lg-peer-ip')?.focus();
			} else {
				const el = document.getElementById('lg-param') as HTMLInputElement | null;
				if (el && !el.disabled) el.focus();
			}
		});
	}
	pushToast({
		kind: 'info',
		title: 'Query ready',
		message: `${opts.command} ${opts.parameter}`.trim(),
		dedupeKey: 'pivot-ready',
		action: hasSelection
			? {
					label: 'Run',
					onClick: () => void run(opts.command, opts.parameter)
				}
			: undefined,
		ttl: 3500
	});
}

/** Resets query stores; for unit tests. */
export function _resetQuery() {
	cancelRun();
	activeRunId = 0;
	command.set(DEFAULT_COMMAND);
	parameter.set('');
	results.set({});
	lastRun.set(null);
	hasRun.set(false);
	isRunning.set(false);
}
