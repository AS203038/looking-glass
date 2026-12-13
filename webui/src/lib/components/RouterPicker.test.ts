import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render } from '@testing-library/svelte';
import { fromJson } from '@bufbuild/protobuf';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';

const getRoutersMock = vi.hoisted(() => vi.fn());

vi.mock('$lib/grpc', async () => {
	const actual = await vi.importActual<typeof import('$lib/grpc')>('$lib/grpc');
	return {
		...actual,
		LookingGlassClient: () => ({
			getRouters: getRoutersMock
		})
	};
});

import { get } from 'svelte/store';
import { _reset as resetRouters, selectedIds } from '$lib/stores/routers';
import { _resetQuery } from '$lib/stores/query';
import { clearToasts, toasts } from '$lib/toast';
import RouterPicker from './RouterPicker.svelte';

describe('RouterPicker', () => {
	beforeEach(() => {
		resetRouters();
		_resetQuery();
		clearToasts();
		getRoutersMock.mockReset();
		window.history.replaceState(null, '', '/');
	});

	it('renders a Retry button on load error and recovers when clicked', async () => {
		getRoutersMock.mockRejectedValueOnce(new Error('rpc unavailable'));
		const { findByRole, findByText } = render(RouterPicker);

		expect(await findByText('Failed to load routers')).toBeTruthy();
		const retryBtn = await findByRole('button', { name: 'Retry' });

		getRoutersMock.mockResolvedValueOnce({
			routers: [
				fromJson(Pb.RouterSchema, {
					id: '1',
					name: 'ams-01',
					location: 'amsterdam',
					bmpActive: true,
					health: { healthy: true }
				}),
				fromJson(Pb.RouterSchema, {
					id: '2',
					name: 'fra-01',
					location: 'frankfurt',
					bmpActive: false,
					health: { healthy: false }
				})
			],
			nextPage: 0
		});

		await fireEvent.click(retryBtn);
		expect(await findByText('ams-01')).toBeTruthy();
		expect(await findByText('BMP')).toBeTruthy();
	});

	it('shows consolidated clickable health/BMP/selected chips, collapse/expand all, and Reset filters action', async () => {
		getRoutersMock.mockResolvedValueOnce({
			routers: [
				fromJson(Pb.RouterSchema, {
					id: '1',
					name: 'ams-01',
					location: 'amsterdam',
					bmpActive: true,
					health: { healthy: true }
				}),
				fromJson(Pb.RouterSchema, {
					id: '2',
					name: 'fra-01',
					location: 'frankfurt',
					health: { healthy: false }
				})
			],
			nextPage: 0
		});

		const { findByText, getByLabelText, getByRole, queryByText } = render(RouterPicker);
		const healthChip = await findByText('1/2 healthy');
		expect(healthChip).toBeTruthy();
		expect(getByRole('button', { name: 'BMP (1)' })).toBeTruthy();
		// Single healthy router is auto-selected when no URL routers param is given.
		expect(get(selectedIds).has(1n)).toBe(true);
		expect(getByRole('button', { name: '1 selected' })).toBeTruthy();

		// Clicking health chip toggles hideUnhealthy
		await fireEvent.click(healthChip);
		expect(queryByText('fra-01')).toBeNull();
		await fireEvent.click(healthChip);
		expect(await findByText('fra-01')).toBeTruthy();

		const collapseBtn = getByRole('button', { name: 'Collapse all' });
		await fireEvent.click(collapseBtn);
		expect(queryByText('ams-01')).toBeNull();
		await fireEvent.click(getByRole('button', { name: 'Expand all' }));
		expect(await findByText('ams-01')).toBeTruthy();

		const searchInput = getByLabelText('Filter routers') as HTMLInputElement;
		await fireEvent.input(searchInput, { target: { value: 'nonexistent' } });
		const resetBtn = getByRole('button', { name: 'Reset filters' });
		await fireEvent.click(resetBtn);
		expect(searchInput.value).toBe('');
		expect(await findByText('ams-01')).toBeTruthy();
	});

	it('warns via toast when URL routers parameter references unavailable routers', async () => {
		window.history.replaceState(null, '', '/#routers=ams-01,missing-rt');
		getRoutersMock.mockResolvedValueOnce({
			routers: [
				fromJson(Pb.RouterSchema, {
					id: '1',
					name: 'ams-01',
					location: 'amsterdam',
					health: { healthy: true }
				})
			],
			nextPage: 0
		});

		const { findByText } = render(RouterPicker);
		await findByText('ams-01');
		expect(get(selectedIds).has(1n)).toBe(true);
		expect(window.location.search).toBe('');
		expect(window.location.hash).toBe('#routers=ams-01&cmd=bgp_route');
		const warn = get(toasts).find((t) => t.kind === 'warning');
		expect(warn?.message).toContain('missing-rt');
	});

	it('hydrates legacy query parameters and migrates them to the hash fragment', async () => {
		window.history.replaceState(null, '', '/?routers=ams-01');
		getRoutersMock.mockResolvedValueOnce({
			routers: [
				fromJson(Pb.RouterSchema, {
					id: '1',
					name: 'ams-01',
					location: 'amsterdam',
					health: { healthy: true }
				})
			],
			nextPage: 0
		});

		const { findByText } = render(RouterPicker);
		await findByText('ams-01');
		expect(get(selectedIds).has(1n)).toBe(true);
		expect(window.location.search).toBe('');
		expect(window.location.hash).toBe('#routers=ams-01&cmd=bgp_route');
	});

	it('renders quiet healthy tiles, unreachable labels, and unified Clear button', async () => {
		getRoutersMock.mockResolvedValueOnce({
			routers: [
				fromJson(Pb.RouterSchema, {
					id: '1',
					name: 'ams-01',
					location: 'amsterdam',
					health: { healthy: true }
				}),
				fromJson(Pb.RouterSchema, {
					id: '2',
					name: 'fra-01',
					location: 'frankfurt',
					health: { healthy: false }
				})
			],
			nextPage: 0
		});

		const { findByRole, getByRole, getByTitle } = render(RouterPicker);
		const healthyTile = await findByRole('button', { name: 'ams-01 — healthy' });
		expect(healthyTile.textContent).not.toContain('healthy');

		const downTile = getByRole('button', { name: 'fra-01 — unreachable' });
		expect(downTile.textContent).toContain('unreachable');
		expect((downTile as HTMLButtonElement).disabled).toBe(true);

		await fireEvent.click(getByTitle('Clear selected routers'));
		expect(get(selectedIds).size).toBe(0);
	});
});
