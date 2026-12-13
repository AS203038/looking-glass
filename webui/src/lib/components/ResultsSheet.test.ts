import { beforeEach, describe, expect, it } from 'vitest';
import { fireEvent, render } from '@testing-library/svelte';
import { get } from 'svelte/store';
import { fromJson } from '@bufbuild/protobuf';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import { _reset as resetRouters, clearSelection, routers, selectMany } from '$lib/stores/routers';
import { _resetQuery, hasRun, isRunning, lastRun, results } from '$lib/stores/query';
import { setSheetState, sheetState } from '$lib/stores/sheet';
import ResultsSheet from './ResultsSheet.svelte';

describe('ResultsSheet', () => {
	beforeEach(() => {
		resetRouters();
		_resetQuery();
		const rt = fromJson(Pb.RouterSchema, {
			id: '1',
			name: 'ams-01',
			location: 'ams',
			health: { healthy: true }
		});
		routers.set([rt]);
		selectMany([1n]);
		hasRun.set(true);
		setSheetState('half');
		lastRun.set({
			command: 'ping',
			parameter: '1.1.1.1',
			routerOrder: ['1'],
			routers: [rt]
		});
		results.set({
			'1': {
				routerId: '1',
				routerName: 'ams-01',
				routerLocation: 'ams',
				status: 'done',
				timestamp: new Date('2026-06-01T12:00:00Z'),
				bytes: new Uint8Array([111, 107]),
				error: null,
				queryCommand: 'ping',
				queryParameter: '1.1.1.1',
				resolvedCommand: 'ping',
				parsed: {
					kind: 'ping',
					data: fromJson(Pb.PingStatsSchema, {
						target: '1.1.1.1',
						packetsSent: 5,
						packetsReceived: 5,
						lossPct: 0,
						rttMinMs: 1,
						rttAvgMs: 2,
						rttMaxMs: 3
					})
				},
				parserKind: Pb.ParserKind.BUILTIN,
				parseStatus: Pb.ParseStatus.OK,
				cached: false,
				nextPageToken: '',
				loadingMore: false,
				retryAttempt: 0
			}
		});
	});

	it('keeps displaying results even after routers are deselected', () => {
		clearSelection();
		const { getByText } = render(ResultsSheet);
		expect(getByText('ams-01')).toBeTruthy();
		expect(getByText(/Ping: 1\.1\.1\.1/)).toBeTruthy();
	});

	it('supports ArrowUp/ArrowDown from peek state without nested buttons', async () => {
		const { container, getByRole } = render(ResultsSheet);
		// Ensure no nested buttons exist in the header.
		expect(container.querySelectorAll('button button')).toHaveLength(0);

		const toggleBtn = getByRole('button', { name: /^Results/i });
		setSheetState('peek');
		await fireEvent.keyDown(toggleBtn, { key: 'ArrowUp' });
		expect(get(sheetState)).toBe('half');

		await fireEvent.keyDown(toggleBtn, { key: 'ArrowUp' });
		expect(get(sheetState)).toBe('full');

		await fireEvent.keyDown(toggleBtn, { key: 'ArrowDown' });
		expect(get(sheetState)).toBe('half');
	});

	it('renders a warning timed out badge and message for command timeout errors', () => {
		results.set({
			'1': {
				...get(results)['1'],
				status: 'error',
				bytes: null,
				parsed: null,
				errorKind: 'timeout',
				error: 'Command timed out: router did not answer in time'
			}
		});
		const { getByText } = render(ResultsSheet);
		expect(getByText('timed out')).toBeTruthy();
		expect(getByText('Command timed out: router did not answer in time')).toBeTruthy();
	});

	it('hides duplicate Stop/Re-run card controls on single-router runs and preserves partial structured output on cancel', () => {
		isRunning.set(true);
		results.set({
			'1': {
				...get(results)['1'],
				status: 'running',
				startedAt: Date.now()
			}
		});
		const { container, queryByRole, unmount } = render(ResultsSheet);
		expect(container.querySelectorAll('button button')).toHaveLength(0);
		expect(queryByRole('button', { name: 'Stop running queries' })).toBeNull();
		expect(queryByRole('button', { name: 'Stop ams-01' })).toBeNull();
		unmount();

		isRunning.set(false);
		results.set({
			'1': {
				...get(results)['1'],
				status: 'error',
				partial: true,
				errorKind: 'canceled',
				error: 'Canceled'
			}
		});
		const second = render(ResultsSheet);
		expect(second.getByText(/partial results/i)).toBeTruthy();
		expect(second.getByText(/Ping: 1\.1\.1\.1/)).toBeTruthy();
		expect(second.queryByRole('button', { name: 'Re-run ams-01' })).toBeNull();
	});

	it('provides maximize/restore, router jump bar, and Tabs/Grid mode switching for multi-router runs', async () => {
		const rt1 = fromJson(Pb.RouterSchema, { id: '1', name: 'ams-01', location: 'ams' });
		const rt2 = fromJson(Pb.RouterSchema, { id: '2', name: 'fra-01', location: 'fra' });
		lastRun.set({
			command: 'ping',
			parameter: '1.1.1.1',
			routerOrder: ['1', '2'],
			routers: [rt1, rt2]
		});
		const base = get(results)['1'];
		results.set({
			'1': base,
			'2': {
				...base,
				routerId: '2',
				routerName: 'fra-01',
				routerLocation: 'fra',
				status: 'error',
				parsed: null,
				bytes: null,
				error: 'timeout'
			}
		});

		const { container, getByRole, queryByText } = render(ResultsSheet);
		expect(container.querySelectorAll('button button')).toHaveLength(0);

		const maxBtn = getByRole('button', { name: 'Maximize results panel' });
		await fireEvent.click(maxBtn);
		expect(get(sheetState)).toBe('full');

		const restoreBtn = getByRole('button', { name: 'Restore half height' });
		await fireEvent.click(restoreBtn);
		expect(get(sheetState)).toBe('half');

		const jumpNav = getByRole('navigation', { name: 'Jump to router result' });
		expect(jumpNav.textContent).toContain('ams-01');
		expect(jumpNav.textContent).toContain('fra-01');
		expect(getByRole('button', { name: /Errors only \(1\)/i })).toBeTruthy();

		// Switch to Tabs mode and focus second router tab
		await fireEvent.click(getByRole('button', { name: 'Switch to tabbed view' }));
		const fraTab = getByRole('tab', { name: 'fra-01' });
		await fireEvent.click(fraTab);
		expect(fraTab.getAttribute('aria-selected')).toBe('true');
		expect(queryByText('timeout')).toBeTruthy();

		// Errors only works in Tabs mode too
		await fireEvent.click(getByRole('button', { name: /Errors only \(1\)/i }));
		expect(queryByText('ams-01')).toBeNull();
		expect(getByRole('tab', { name: 'fra-01' })).toBeTruthy();
	});

	it('consolidates download and JSON export into a portaled Export menu when structured output exists', async () => {
		const { findByRole, getByRole } = render(ResultsSheet);
		const exportBtn = getByRole('button', { name: /Export/i });
		await fireEvent.click(exportBtn);
		const menu = await findByRole('menu', { name: 'Export options' });
		expect(menu.parentElement).toBe(document.body);
		expect(menu.textContent).toContain('Download .txt');
		expect(menu.textContent).toContain('Export .json');
	});
});
