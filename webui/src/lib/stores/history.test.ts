import { beforeEach, describe, expect, it, vi } from 'vitest';
import { get } from 'svelte/store';
import { fromJson } from '@bufbuild/protobuf';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import type { ExecResult } from './query';
import { clearHistory, deleteHistoryEntry, history, pushHistory, restoreHistory } from './history';

const makeRouter = (id: number, name: string) =>
	fromJson(Pb.RouterSchema, { id: String(id), name, location: 'ams' });

const makeResult = (overrides: Partial<ExecResult> = {}): ExecResult => ({
	routerId: '1',
	routerName: 'rt-1',
	routerLocation: 'ams',
	status: 'done',
	timestamp: new Date('2026-06-01T10:00:00Z'),
	bytes: new Uint8Array([111, 107]),
	error: null,
	queryCommand: 'ping',
	queryParameter: '1.1.1.1',
	resolvedCommand: 'ping',
	parsed: null,
	parserKind: Pb.ParserKind.UNSPECIFIED,
	parseStatus: Pb.ParseStatus.DISABLED,
	cached: false,
	nextPageToken: '',
	loadingMore: false,
	retryAttempt: 0,
	...overrides
});

describe('history store', () => {
	beforeEach(() => {
		localStorage.clear();
		clearHistory();
		vi.restoreAllMocks();
	});

	it('skips all-error runs and deduplicates cached hits', () => {
		const rt = makeRouter(1, 'rt-1');
		pushHistory('ping', '1.1.1.1', [rt], { '1': makeResult({ status: 'error', error: 'boom' }) });
		expect(get(history)).toHaveLength(0);

		const ts = new Date('2026-06-01T10:00:00Z');
		pushHistory('ping', '1.1.1.1', [rt], { '1': makeResult({ cached: true, timestamp: ts }) });
		pushHistory('ping', '1.1.1.1', [rt], { '1': makeResult({ cached: true, timestamp: ts }) });
		expect(get(history)).toHaveLength(1);
	});

	it('recovers when localStorage throws QuotaExceededError', () => {
		const rt = makeRouter(1, 'rt-1');
		const origSetItem = Storage.prototype.setItem;
		let callCount = 0;
		vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (
			this: Storage,
			key: string,
			value: string
		) {
			callCount++;
			if (callCount === 1) {
				throw new DOMException('QuotaExceededError', 'QuotaExceededError');
			}
			return origSetItem.call(this, key, value);
		});

		const huge = new Uint8Array(300_000).fill(65);
		pushHistory('bgp_route', '1.1.1.0/24', [rt], { '1': makeResult({ bytes: huge }) });
		pushHistory('ping', '8.8.8.8', [rt], { '1': makeResult() });
		expect(get(history).length).toBe(2);
	});

	it('supports deleting individual entries, clearing history, and restoring snapshots', () => {
		const rt = makeRouter(1, 'rt-1');
		pushHistory('ping', '1.1.1.1', [rt], { '1': makeResult() });
		pushHistory('ping', '8.8.8.8', [rt], { '1': makeResult({ queryParameter: '8.8.8.8' }) });
		const entries = get(history);
		expect(entries).toHaveLength(2);

		const snapshot = [...entries];
		deleteHistoryEntry(entries[0].id);
		expect(get(history)).toHaveLength(1);
		clearHistory();
		expect(get(history)).toHaveLength(0);

		restoreHistory(snapshot);
		expect(get(history)).toHaveLength(2);
	});

	it('strips >1 MiB bytes and >2000 parsed rows before localStorage serialization while keeping in-memory entry intact', () => {
		const rt = makeRouter(1, 'rt-1');
		const hugeBytes = new Uint8Array(1024 * 1024 + 64).fill(65);
		const manyPaths = Array.from(
			{ length: 2005 },
			(_, i) =>
				fromJson(Pb.BGPPathsSchema, {
					paths: [{ prefix: `10.${(i >> 8) & 255}.${i & 255}.0/24`, nexthop: '10.0.0.1' }]
				}).paths[0]
		);
		const parsed = fromJson(Pb.BGPPathsSchema, {});
		parsed.paths = manyPaths;

		pushHistory('bgp_community', '65000:100', [rt], {
			'1': makeResult({
				queryCommand: 'bgp_community',
				queryParameter: '65000:100',
				bytes: hugeBytes,
				parsed: { kind: 'bgp_paths', data: parsed }
			})
		});

		const inMem = get(history)[0].results['1'];
		expect(inMem.bytes?.byteLength).toBe(1024 * 1024 + 64);
		expect(inMem.parsed?.kind).toBe('bgp_paths');
		if (inMem.parsed?.kind === 'bgp_paths') {
			expect(inMem.parsed.data.paths).toHaveLength(2005);
		}

		const persisted = JSON.parse(localStorage.getItem('lg-history') ?? '[]');
		expect(persisted).toHaveLength(1);
		expect(persisted[0].results['1'].bytes).toBeNull();
		expect(persisted[0].results['1'].parsed).toBeNull();
	});
});
