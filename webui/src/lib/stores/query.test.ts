import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { get } from 'svelte/store';
import { fromJson } from '@bufbuild/protobuf';
import { ConnectError, Code } from '@connectrpc/connect';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';

const clientMock = vi.hoisted(() => ({
	ping: vi.fn(),
	traceroute: vi.fn(),
	bGPSummary: vi.fn(),
	bGPRoute: vi.fn(),
	bGPCommunity: vi.fn(),
	bGPLargeCommunity: vi.fn(),
	bGPASPath: vi.fn(),
	bGPPeerRoutes: vi.fn(),
	pingStream: vi.fn(),
	tracerouteStream: vi.fn(),
	bGPSummaryStream: vi.fn(),
	bGPRouteStream: vi.fn(),
	bGPCommunityStream: vi.fn(),
	bGPLargeCommunityStream: vi.fn(),
	bGPASPathStream: vi.fn(),
	bGPPeerRoutesStream: vi.fn()
}));

function makeStream<T>(items: T[], err?: unknown): AsyncIterable<T> {
	return {
		async *[Symbol.asyncIterator]() {
			for (const item of items) {
				yield item;
			}
			if (err) {
				throw err;
			}
		}
	};
}

vi.mock('$lib/grpc', async () => {
	const actual = await vi.importActual<typeof import('$lib/grpc')>('$lib/grpc');
	return {
		...actual,
		LookingGlassClient: () => clientMock
	};
});

import { clearToasts, toasts } from '$lib/toast';
import { _reset as resetRouters, routers, selectMany } from './routers';
import {
	_resetQuery,
	cancelRouter,
	cancelRun,
	formatPeerRoutesParam,
	formatRpcError,
	isRunning,
	loadMorePeerRoutes,
	parsePeerRoutesParam,
	results,
	run
} from './query';

const makeRouter = (id: number, name: string) =>
	fromJson(Pb.RouterSchema, { id: String(id), name, location: 'fra', health: { healthy: true } });

describe('query store', () => {
	beforeEach(() => {
		clearToasts();
		resetRouters();
		_resetQuery();
		for (const fn of Object.values(clientMock)) fn.mockReset();
		routers.set([makeRouter(1, 'rt-1')]);
		selectMany([1n]);
	});

	afterEach(() => {
		vi.useRealTimers();
	});

	it('parses and formats bgp_peer_routes parameters for both IP and name-only queries', () => {
		expect(parsePeerRoutesParam('192.0.2.1 accepted transit')).toEqual({
			peerIp: '192.0.2.1',
			queryType: 'accepted',
			peerName: 'transit'
		});
		expect(parsePeerRoutesParam('name=ix-peer rejected')).toEqual({
			peerIp: '',
			queryType: 'rejected',
			peerName: 'ix-peer'
		});
		expect(formatPeerRoutesParam('', 'advertised', 'ix-peer')).toBe('name=ix-peer advertised');
		expect(formatPeerRoutesParam('192.0.2.1', 'received', '')).toBe('192.0.2.1 received');
	});

	it('caps ResourceExhausted retries at 5 attempts', async () => {
		vi.useFakeTimers();
		clientMock.pingStream.mockImplementation(() =>
			makeStream([], new ConnectError('busy', Code.ResourceExhausted))
		);

		const runPromise = run('ping', '1.1.1.1');
		await vi.runAllTimersAsync();
		await runPromise;

		expect(clientMock.pingStream).toHaveBeenCalledTimes(6);
		expect(get(results)['1'].status).toBe('error');
		expect(get(isRunning)).toBe(false);
	});

	it('cancels an in-flight execution cleanly via cancelRun', async () => {
		clientMock.pingStream.mockImplementation((_req: unknown, opts?: { signal?: AbortSignal }) => ({
			[Symbol.asyncIterator]() {
				return {
					next: () =>
						new Promise<IteratorResult<unknown>>((_resolve, reject) => {
							opts?.signal?.addEventListener('abort', () => {
								reject(new DOMException('Aborted', 'AbortError'));
							});
						})
				};
			}
		}));

		const runPromise = run('ping', '1.1.1.1');
		expect(get(isRunning)).toBe(true);
		cancelRun();
		await runPromise;

		expect(get(isRunning)).toBe(false);
		expect(get(results)['1'].status).toBe('error');
		expect(get(results)['1'].error).toBe('Canceled');
	});

	it('supports bgp_peer_routes pagination via loadMorePeerRoutes stream', async () => {
		clientMock.bGPPeerRoutesStream
			.mockReturnValueOnce(
				makeStream([
					fromJson(Pb.BGPPeerRoutesStreamResponseSchema, {
						chunk: btoa('page1')
					}),
					fromJson(Pb.BGPPeerRoutesStreamResponseSchema, {
						paths: { paths: [{ prefix: '192.0.2.0/24', nexthop: '10.0.0.1' }] }
					}),
					fromJson(Pb.BGPPeerRoutesStreamResponseSchema, {
						complete: {
							parseStatus: 'PARSE_STATUS_OK',
							nextPageToken: '50'
						}
					})
				])
			)
			.mockReturnValueOnce(
				makeStream([
					fromJson(Pb.BGPPeerRoutesStreamResponseSchema, {
						chunk: btoa('page2')
					}),
					fromJson(Pb.BGPPeerRoutesStreamResponseSchema, {
						paths: { paths: [{ prefix: '198.51.100.0/24', nexthop: '10.0.0.1' }] }
					}),
					fromJson(Pb.BGPPeerRoutesStreamResponseSchema, {
						complete: {
							parseStatus: 'PARSE_STATUS_OK',
							nextPageToken: ''
						}
					})
				])
			);

		await run('bgp_peer_routes', 'name=ix-peer accepted');
		expect(clientMock.bGPPeerRoutesStream).toHaveBeenCalledWith(
			expect.objectContaining({
				peerIp: '',
				peerName: 'ix-peer',
				queryType: Pb.PeerRouteQueryType.ACCEPTED,
				limit: 50
			}),
			expect.anything()
		);
		expect(get(results)['1'].nextPageToken).toBe('50');

		await loadMorePeerRoutes('1');
		const updated = get(results)['1'];
		expect(updated.nextPageToken).toBe('');
		expect(updated.parsed?.kind).toBe('bgp_paths');
		if (updated.parsed?.kind === 'bgp_paths') {
			expect(updated.parsed.data.paths.map((p) => p.prefix)).toEqual([
				'192.0.2.0/24',
				'198.51.100.0/24'
			]);
		}
	});

	it('streams ping chunks progressively while running and falls back to unary on Unimplemented', async () => {
		let releaseSecond!: () => void;
		const secondGate = new Promise<void>((r) => {
			releaseSecond = r;
		});
		clientMock.pingStream.mockImplementationOnce(() => ({
			async *[Symbol.asyncIterator]() {
				yield fromJson(Pb.PingStreamResponseSchema, { chunk: btoa('line1\n') });
				await secondGate;
				yield fromJson(Pb.PingStreamResponseSchema, { chunk: btoa('line2\n') });
				yield fromJson(Pb.PingStreamResponseSchema, {
					complete: {
						parseStatus: 'PARSE_STATUS_OK',
						parserKind: 'PARSER_KIND_BUILTIN',
						parsed: { packetsSent: 2, packetsReceived: 2, lossPct: 0 }
					}
				});
			}
		}));

		const runPromise = run('ping', '1.1.1.1');
		await Promise.resolve();
		await Promise.resolve();
		expect(get(results)['1'].status).toBe('running');
		expect(new TextDecoder().decode(get(results)['1'].bytes ?? new Uint8Array())).toBe('line1\n');
		releaseSecond();
		await runPromise;

		const final = get(results)['1'];
		expect(final.status).toBe('done');
		expect(new TextDecoder().decode(final.bytes ?? new Uint8Array())).toBe('line1\nline2\n');
		expect(final.parsed?.kind).toBe('ping');

		// Fallback to legacy unary RPC when stream fails with Code.Unimplemented.
		clientMock.pingStream.mockImplementationOnce(() =>
			makeStream([], new ConnectError('unimplemented', Code.Unimplemented))
		);
		clientMock.ping.mockResolvedValueOnce(
			fromJson(Pb.PingResponseSchema, {
				result: btoa('legacy-ping'),
				parseStatus: 'PARSE_STATUS_DISABLED'
			})
		);
		await run('ping', '8.8.8.8');
		expect(clientMock.ping).toHaveBeenCalledTimes(1);
		expect(get(results)['1'].status).toBe('done');
		expect(new TextDecoder().decode(get(results)['1'].bytes ?? new Uint8Array())).toBe(
			'legacy-ping'
		);
	});

	it('formats DeadlineExceeded and HTTP 504 fallback as command timeouts', async () => {
		expect(
			formatRpcError(new ConnectError('router did not answer in time', Code.DeadlineExceeded))
		).toEqual({
			message: 'Command timed out: router did not answer in time',
			kind: 'timeout'
		});
		expect(formatRpcError(new ConnectError('', Code.DeadlineExceeded))).toEqual({
			message: 'Command timed out',
			kind: 'timeout'
		});
		expect(formatRpcError(new ConnectError('HTTP 504', Code.Unavailable))).toEqual({
			message: 'Command timed out (upstream gateway timeout: HTTP 504)',
			kind: 'timeout'
		});

		clientMock.bGPLargeCommunityStream.mockImplementationOnce(() =>
			makeStream([], new ConnectError('router did not answer in time', Code.DeadlineExceeded))
		);
		await run('bgp_community', '214503:5:30893');
		expect(get(results)['1'].status).toBe('error');
		expect(get(results)['1'].errorKind).toBe('timeout');
		expect(get(results)['1'].error).toBe('Command timed out: router did not answer in time');
	});

	it('surfaces a timeout toast when loadMorePeerRoutes times out', async () => {
		clientMock.bGPPeerRoutesStream
			.mockReturnValueOnce(
				makeStream([
					fromJson(Pb.BGPPeerRoutesStreamResponseSchema, {
						chunk: btoa('page1')
					}),
					fromJson(Pb.BGPPeerRoutesStreamResponseSchema, {
						paths: { paths: [{ prefix: '192.0.2.0/24', nexthop: '10.0.0.1' }] }
					}),
					fromJson(Pb.BGPPeerRoutesStreamResponseSchema, {
						complete: {
							parseStatus: 'PARSE_STATUS_OK',
							nextPageToken: '50'
						}
					})
				])
			)
			.mockReturnValueOnce(
				makeStream([], new ConnectError('router did not answer in time', Code.DeadlineExceeded))
			);

		await run('bgp_peer_routes', '192.0.2.1 received');
		await loadMorePeerRoutes('1');

		const list = get(toasts);
		expect(list).toHaveLength(1);
		expect(list[0].kind).toBe('error');
		expect(list[0].title).toBe('Command timed out');
		expect(list[0].message).toBe('Command timed out: router did not answer in time');
	});

	it('accumulates multi-batch paths incrementally and clears parsed on PARSE_FAILED complete', async () => {
		let releaseBatch2!: () => void;
		const batch2Gate = new Promise<void>((r) => {
			releaseBatch2 = r;
		});
		clientMock.bGPCommunityStream.mockImplementationOnce(() => ({
			async *[Symbol.asyncIterator]() {
				yield fromJson(Pb.BGPCommunityStreamResponseSchema, {
					chunk: btoa('{"routes":{\n')
				});
				yield fromJson(Pb.BGPCommunityStreamResponseSchema, {
					paths: { paths: [{ prefix: '192.0.2.0/24', nexthop: '10.0.0.1' }] }
				});
				await batch2Gate;
				yield fromJson(Pb.BGPCommunityStreamResponseSchema, {
					paths: { paths: [{ prefix: '198.51.100.0/24', nexthop: '10.0.0.2' }] }
				});
				yield fromJson(Pb.BGPCommunityStreamResponseSchema, {
					complete: { parseStatus: 'PARSE_STATUS_OK', parserKind: 'PARSER_KIND_NATIVE_JSON' }
				});
			}
		}));

		const runPromise = run('bgp_community', '65000:100');
		await new Promise((r) => setTimeout(r, 0));
		const live = get(results)['1'];
		expect(live.status).toBe('running');
		expect(live.parsed?.kind).toBe('bgp_paths');
		if (live.parsed?.kind === 'bgp_paths') {
			expect(live.parsed.data.paths).toHaveLength(1);
		}
		releaseBatch2();
		await runPromise;

		const done = get(results)['1'];
		expect(done.status).toBe('done');
		if (done.parsed?.kind === 'bgp_paths') {
			expect(done.parsed.data.paths).toHaveLength(2);
		}

		// Mid-stream rows followed by PARSE_STATUS_PARSE_FAILED must clear parsed and fall back to raw.
		clientMock.bGPSummaryStream.mockReturnValueOnce(
			makeStream([
				fromJson(Pb.BGPSummaryStreamResponseSchema, { chunk: btoa('raw-bad') }),
				fromJson(Pb.BGPSummaryStreamResponseSchema, {
					peers: { peers: [{ peerIp: '10.0.0.1', peerAsn: 65001 }] }
				}),
				fromJson(Pb.BGPSummaryStreamResponseSchema, {
					complete: { parseStatus: 'PARSE_STATUS_PARSE_FAILED', parserKind: 'PARSER_KIND_TEXTFSM' }
				})
			])
		);
		await run('bgp_summary', '');
		const failed = get(results)['1'];
		expect(failed.status).toBe('done');
		expect(failed.parseStatus).toBe(Pb.ParseStatus.PARSE_FAILED);
		expect(failed.parsed).toBeNull();
		expect(new TextDecoder().decode(failed.bytes ?? new Uint8Array())).toBe('raw-bad');
	});

	it('caps retained raw bytes at 4 MiB while still accumulating all streamed BGPPath batches', async () => {
		const bigChunk = new Uint8Array(1024 * 1024).fill(65);
		clientMock.bGPCommunityStream.mockImplementationOnce(() =>
			makeStream([
				fromJson(Pb.BGPCommunityStreamResponseSchema, {
					chunk: btoa(String.fromCharCode(...bigChunk.subarray(0, 1024)))
				}),
				{
					...fromJson(Pb.BGPCommunityStreamResponseSchema, {}),
					event: { case: 'chunk', value: bigChunk }
				} as Pb.BGPCommunityStreamResponse,
				{
					...fromJson(Pb.BGPCommunityStreamResponseSchema, {}),
					event: { case: 'chunk', value: bigChunk }
				} as Pb.BGPCommunityStreamResponse,
				{
					...fromJson(Pb.BGPCommunityStreamResponseSchema, {}),
					event: { case: 'chunk', value: bigChunk }
				} as Pb.BGPCommunityStreamResponse,
				{
					...fromJson(Pb.BGPCommunityStreamResponseSchema, {}),
					event: { case: 'chunk', value: bigChunk }
				} as Pb.BGPCommunityStreamResponse,
				fromJson(Pb.BGPCommunityStreamResponseSchema, {
					paths: {
						paths: [
							{ prefix: '192.0.2.0/24', nexthop: '10.0.0.1' },
							{ prefix: '198.51.100.0/24', nexthop: '10.0.0.2' }
						]
					}
				}),
				fromJson(Pb.BGPCommunityStreamResponseSchema, {
					complete: { parseStatus: 'PARSE_STATUS_OK', parserKind: 'PARSER_KIND_TEXTFSM' }
				})
			])
		);

		await run('bgp_community', '65000:100');
		const res = get(results)['1'];
		expect(res.status).toBe('done');
		expect(res.bytes).not.toBeNull();
		const text = new TextDecoder().decode(res.bytes ?? new Uint8Array());
		expect(text).toContain('raw output truncated at 4 MiB in browser');
		expect(res.bytes!.byteLength).toBeLessThan(4 * 1024 * 1024 + 256);
		expect(res.parsed?.kind).toBe('bgp_paths');
		if (res.parsed?.kind === 'bgp_paths') {
			expect(res.parsed.data.paths).toHaveLength(2);
		}
	});

	it('streams live ping stats and traceroute hops incrementally before completion', async () => {
		let releasePing!: () => void;
		const pingGate = new Promise<void>((r) => {
			releasePing = r;
		});
		clientMock.pingStream.mockImplementationOnce(() => ({
			async *[Symbol.asyncIterator]() {
				yield fromJson(Pb.PingStreamResponseSchema, {
					stats: {
						target: '1.1.1.1',
						packetsSent: 1,
						packetsReceived: 1,
						rttMinMs: 2,
						rttAvgMs: 2,
						rttMaxMs: 2
					}
				});
				await pingGate;
				yield fromJson(Pb.PingStreamResponseSchema, {
					complete: {
						parseStatus: 'PARSE_STATUS_OK',
						parserKind: 'PARSER_KIND_TEXTFSM',
						parsed: {
							target: '1.1.1.1',
							packetsSent: 2,
							packetsReceived: 2,
							rttMinMs: 2,
							rttAvgMs: 3,
							rttMaxMs: 4
						}
					}
				});
			}
		}));

		const pingPromise = run('ping', '1.1.1.1');
		await new Promise((r) => setTimeout(r, 0));
		const livePing = get(results)['1'];
		expect(livePing.status).toBe('running');
		expect(livePing.parsed?.kind).toBe('ping');
		if (livePing.parsed?.kind === 'ping') {
			expect(livePing.parsed.data.packetsReceived).toBe(1);
		}
		releasePing();
		await pingPromise;
		const donePing = get(results)['1'];
		expect(donePing.status).toBe('done');
		if (donePing.parsed?.kind === 'ping') {
			expect(donePing.parsed.data.packetsReceived).toBe(2);
		}

		let releaseTrace!: () => void;
		const traceGate = new Promise<void>((r) => {
			releaseTrace = r;
		});
		clientMock.tracerouteStream.mockImplementationOnce(() => ({
			async *[Symbol.asyncIterator]() {
				yield fromJson(Pb.TracerouteStreamResponseSchema, {
					hop: { ttl: 1, probes: [{ ip: '10.0.0.1', rttMs: 0.5 }] }
				});
				yield fromJson(Pb.TracerouteStreamResponseSchema, {
					hop: { ttl: 1, probes: [{ ip: '10.0.0.2', rttMs: 1.0 }] }
				});
				await traceGate;
				yield fromJson(Pb.TracerouteStreamResponseSchema, {
					complete: {
						parseStatus: 'PARSE_STATUS_OK',
						parserKind: 'PARSER_KIND_TEXTFSM',
						parsed: {
							target: '1.1.1.1',
							hops: [
								{
									ttl: 1,
									probes: [
										{ ip: '10.0.0.1', rttMs: 0.5 },
										{ ip: '10.0.0.2', rttMs: 1.0 }
									]
								}
							]
						}
					}
				});
			}
		}));

		const tracePromise = run('traceroute', '1.1.1.1');
		await new Promise<void>((r) => requestAnimationFrame(() => setTimeout(r, 0)));
		const liveTrace = get(results)['1'];
		expect(liveTrace.status).toBe('running');
		expect(liveTrace.parsed?.kind).toBe('traceroute');
		if (liveTrace.parsed?.kind === 'traceroute') {
			expect(liveTrace.parsed.data.hops).toHaveLength(1);
			expect(liveTrace.parsed.data.hops[0].probes).toHaveLength(2);
		}
		releaseTrace();
		await tracePromise;
		const doneTrace = get(results)['1'];
		expect(doneTrace.status).toBe('done');
		expect(doneTrace.parsed?.kind).toBe('traceroute');
	});

	it('does not mutate earlier live paths or peers snapshots in place when later batches arrive', async () => {
		let releaseSecond!: () => void;
		const gate = new Promise<void>((r) => {
			releaseSecond = r;
		});
		clientMock.bGPCommunityStream.mockImplementationOnce(() => ({
			async *[Symbol.asyncIterator]() {
				yield fromJson(Pb.BGPCommunityStreamResponseSchema, {
					paths: { paths: [{ prefix: '192.0.2.0/24', nexthop: '10.0.0.1' }] }
				});
				await gate;
				yield fromJson(Pb.BGPCommunityStreamResponseSchema, {
					paths: { paths: [{ prefix: '198.51.100.0/24', nexthop: '10.0.0.2' }] }
				});
				yield fromJson(Pb.BGPCommunityStreamResponseSchema, {
					complete: { parseStatus: 'PARSE_STATUS_OK', parserKind: 'PARSER_KIND_TEXTFSM' }
				});
			}
		}));

		const p = run('bgp_community', '65000:100');
		await new Promise((r) => setTimeout(r, 0));
		const firstSnapshot = get(results)['1'].parsed;
		expect(firstSnapshot?.kind).toBe('bgp_paths');
		releaseSecond();
		await p;
		if (firstSnapshot?.kind === 'bgp_paths') {
			expect(firstSnapshot.data.paths).toHaveLength(1);
		}
		const finalRes = get(results)['1'].parsed;
		if (finalRes?.kind === 'bgp_paths') {
			expect(finalRes.data.paths).toHaveLength(2);
		}
	});

	it('passes StreamMode.PREFER_STRUCTURED uniformly across all WebUI streams', async () => {
		clientMock.bGPRouteStream.mockReturnValueOnce(
			makeStream([
				fromJson(Pb.BGPRouteStreamResponseSchema, {
					paths: { paths: [{ prefix: '192.0.2.0/24', nexthop: '10.0.0.1' }] }
				}),
				fromJson(Pb.BGPRouteStreamResponseSchema, {
					complete: { parseStatus: 'PARSE_STATUS_OK', parserKind: 'PARSER_KIND_NATIVE_JSON' }
				})
			])
		);
		clientMock.bGPSummaryStream.mockReturnValueOnce(
			makeStream([
				fromJson(Pb.BGPSummaryStreamResponseSchema, {
					complete: { parseStatus: 'PARSE_STATUS_OK', parserKind: 'PARSER_KIND_NATIVE_JSON' }
				})
			])
		);
		clientMock.pingStream.mockReturnValueOnce(
			makeStream([
				fromJson(Pb.PingStreamResponseSchema, {
					complete: { parseStatus: 'PARSE_STATUS_OK', parserKind: 'PARSER_KIND_BUILTIN' }
				})
			])
		);
		clientMock.tracerouteStream.mockReturnValueOnce(
			makeStream([
				fromJson(Pb.TracerouteStreamResponseSchema, {
					complete: { parseStatus: 'PARSE_STATUS_OK', parserKind: 'PARSER_KIND_BUILTIN' }
				})
			])
		);

		await run('bgp_route', '192.0.2.0/24');
		expect(clientMock.bGPRouteStream).toHaveBeenCalledWith(
			expect.objectContaining({ mode: Pb.StreamMode.PREFER_STRUCTURED }),
			expect.anything()
		);

		await run('bgp_summary', '');
		expect(clientMock.bGPSummaryStream).toHaveBeenCalledWith(
			expect.objectContaining({ mode: Pb.StreamMode.PREFER_STRUCTURED }),
			expect.anything()
		);

		await run('ping', '1.1.1.1');
		expect(clientMock.pingStream).toHaveBeenCalledWith(
			expect.objectContaining({ mode: Pb.StreamMode.PREFER_STRUCTURED }),
			expect.anything()
		);

		await run('traceroute', '1.1.1.1');
		expect(clientMock.tracerouteStream).toHaveBeenCalledWith(
			expect.objectContaining({ mode: Pb.StreamMode.PREFER_STRUCTURED }),
			expect.anything()
		);
	});

	it('preserves already-streamed partial paths when canceled or timed out mid-stream', async () => {
		let releaseHang!: () => void;
		const hangGate = new Promise<void>((r) => {
			releaseHang = r;
		});
		clientMock.bGPRouteStream.mockImplementationOnce(
			(_req: unknown, opts?: { signal?: AbortSignal }) => ({
				async *[Symbol.asyncIterator]() {
					yield fromJson(Pb.BGPRouteStreamResponseSchema, {
						paths: { paths: [{ prefix: '192.0.2.0/24', nexthop: '10.0.0.1' }] }
					});
					await new Promise<void>((resolve, reject) => {
						void hangGate.then(resolve);
						opts?.signal?.addEventListener('abort', () => {
							reject(new DOMException('Aborted', 'AbortError'));
						});
					});
				}
			})
		);

		const cancelPromise = run('bgp_route', '192.0.2.0/24');
		await new Promise((r) => setTimeout(r, 0));
		cancelRun();
		await cancelPromise;

		const canceledRes = get(results)['1'];
		expect(canceledRes.status).toBe('error');
		expect(canceledRes.errorKind).toBe('canceled');
		expect(canceledRes.partial).toBe(true);
		expect(canceledRes.parsed?.kind).toBe('bgp_paths');
		if (canceledRes.parsed?.kind === 'bgp_paths') {
			expect(canceledRes.parsed.data.paths).toHaveLength(1);
		}
		releaseHang();

		clientMock.bGPRouteStream.mockImplementationOnce(() => ({
			async *[Symbol.asyncIterator]() {
				yield fromJson(Pb.BGPRouteStreamResponseSchema, {
					paths: { paths: [{ prefix: '198.51.100.0/24', nexthop: '10.0.0.2' }] }
				});
				throw new ConnectError('router did not answer in time', Code.DeadlineExceeded);
			}
		}));

		await run('bgp_route', '198.51.100.0/24');
		const timedOutRes = get(results)['1'];
		expect(timedOutRes.status).toBe('error');
		expect(timedOutRes.errorKind).toBe('timeout');
		expect(timedOutRes.partial).toBe(true);
		expect(timedOutRes.parsed?.kind).toBe('bgp_paths');
		if (timedOutRes.parsed?.kind === 'bgp_paths') {
			expect(timedOutRes.parsed.data.paths).toHaveLength(1);
		}
	});

	it('cancelRouter aborts only the targeted router while siblings finish normally', async () => {
		routers.set([makeRouter(1, 'rt-1'), makeRouter(2, 'rt-2')]);
		selectMany([1n, 2n]);

		let releaseRt2!: () => void;
		const rt2Gate = new Promise<void>((r) => {
			releaseRt2 = r;
		});
		clientMock.bGPRouteStream.mockImplementation(
			(req: { routerId: bigint }, opts?: { signal?: AbortSignal }) => {
				if (req.routerId === 1n) {
					return {
						async *[Symbol.asyncIterator]() {
							yield fromJson(Pb.BGPRouteStreamResponseSchema, {
								paths: { paths: [{ prefix: '192.0.2.0/24', nexthop: '10.0.0.1' }] }
							});
							await new Promise<void>((_resolve, reject) => {
								opts?.signal?.addEventListener('abort', () => {
									reject(new DOMException('Aborted', 'AbortError'));
								});
							});
						}
					};
				}
				return {
					async *[Symbol.asyncIterator]() {
						await rt2Gate;
						yield fromJson(Pb.BGPRouteStreamResponseSchema, {
							paths: { paths: [{ prefix: '203.0.113.0/24', nexthop: '10.0.0.2' }] }
						});
						yield fromJson(Pb.BGPRouteStreamResponseSchema, {
							complete: { parseStatus: 'PARSE_STATUS_OK', parserKind: 'PARSER_KIND_NATIVE_JSON' }
						});
					}
				};
			}
		);

		const runPromise = run('bgp_route', '192.0.2.0/24');
		await new Promise((r) => setTimeout(r, 0));
		cancelRouter('1');
		releaseRt2();
		await runPromise;

		const r1 = get(results)['1'];
		const r2 = get(results)['2'];
		expect(r1.status).toBe('error');
		expect(r1.errorKind).toBe('canceled');
		expect(r1.partial).toBe(true);
		expect(r2.status).toBe('done');
		expect(r2.parsed?.kind).toBe('bgp_paths');
	});
});
