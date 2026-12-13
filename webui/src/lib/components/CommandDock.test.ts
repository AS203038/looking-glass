import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render } from '@testing-library/svelte';
import { fromJson } from '@bufbuild/protobuf';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import { _reset as resetRouters, routers, selectMany } from '$lib/stores/routers';
import { _resetQuery, command, hasRun, parameter } from '$lib/stores/query';
import { collapseDock, hideSheet, setSheetState, sheetState } from '$lib/stores/sheet';
import { get } from 'svelte/store';
import { _resetCommunitiesStore, communityCatalog } from '$lib/stores/communities';
import * as grpc from '$lib/grpc';
import CommandDock from './CommandDock.svelte';

describe('CommandDock', () => {
	beforeEach(() => {
		vi.restoreAllMocks();
		_resetCommunitiesStore();
		resetRouters();
		_resetQuery();
		hideSheet();
		collapseDock();
		routers.set([
			fromJson(Pb.RouterSchema, {
				id: '1',
				name: 'ams-01',
				location: 'ams',
				health: { healthy: true }
			})
		]);
		selectMany([1n]);
	});

	it('disables parameter input when bgp_summary is selected and enables Execute', async () => {
		const { getByLabelText, getByRole } = render(CommandDock);
		const select = getByLabelText('Action') as HTMLSelectElement;
		await fireEvent.change(select, { target: { value: 'bgp_summary' } });

		const paramInput = getByLabelText('Parameter') as HTMLInputElement;
		expect(paramInput.disabled).toBe(true);
		const execBtn = getByRole('button', { name: 'Execute' }) as HTMLButtonElement;
		expect(execBtn.disabled).toBe(false);
	});

	it('validates BGP standard and large community integer bounds', async () => {
		const { getByLabelText, getByRole, findByText } = render(CommandDock);
		await fireEvent.change(getByLabelText('Action'), { target: { value: 'bgp_community' } });

		const paramInput = getByLabelText('Parameter') as HTMLInputElement;
		await fireEvent.input(paramInput, { target: { value: '65000:999999' } });

		expect(await findByText(/between 0 and 65535/i)).toBeTruthy();
		expect((getByRole('button', { name: 'Execute' }) as HTMLButtonElement).disabled).toBe(true);

		await fireEvent.input(paramInput, { target: { value: '203038:100:200' } });
		expect(await findByText(/Large Community/i)).toBeTruthy();
		expect((getByRole('button', { name: 'Execute' }) as HTMLButtonElement).disabled).toBe(false);
	});

	it('renders structured Peer IP, Peer Name, and RIB controls for bgp_peer_routes', async () => {
		command.set('bgp_peer_routes');
		parameter.set('');
		const { getByLabelText, getByRole } = render(CommandDock);

		const nameInput = getByLabelText('Peer Name') as HTMLInputElement;
		const ribSelect = getByLabelText('RIB') as HTMLSelectElement;
		await fireEvent.input(nameInput, { target: { value: 'peer-a' } });
		await fireEvent.change(ribSelect, { target: { value: 'accepted' } });

		expect((getByRole('button', { name: 'Execute' }) as HTMLButtonElement).disabled).toBe(false);
	});

	it('shows community autocomplete suggestions and catalog preview for bgp_community with zero decode RPCs', async () => {
		const mockClient = {
			listCommunityDefinitions: vi.fn().mockResolvedValue(
				fromJson(Pb.ListCommunityDefinitionsResponseSchema, {
					definitions: [
						{
							name: 'BLACKHOLE',
							displayLabel: 'BLACKHOLE',
							patternExample: '65535:666',
							exact: true,
							category: 'COMMUNITY_CATEGORY_ACTION',
							description: 'Drop traffic to prefix'
						}
					]
				})
			)
		};
		vi.spyOn(grpc, 'LookingGlassClient').mockReturnValue(
			mockClient as unknown as ReturnType<typeof grpc.LookingGlassClient>
		);

		const { container, getByLabelText, findByRole } = render(CommandDock);
		await fireEvent.change(getByLabelText('Action'), { target: { value: 'bgp_community' } });

		communityCatalog.set([
			fromJson(Pb.CommunityDefinitionEntrySchema, {
				name: 'BLACKHOLE',
				displayLabel: 'BLACKHOLE',
				patternExample: '65535:666',
				exact: true,
				category: 'COMMUNITY_CATEGORY_ACTION',
				description: 'Drop traffic to prefix'
			})
		]);

		const paramInput = getByLabelText('Parameter') as HTMLInputElement;
		await fireEvent.focus(paramInput);
		await fireEvent.input(paramInput, { target: { value: 'black' } });

		const listbox = await findByRole('listbox', { name: 'Community suggestions' });
		expect(listbox.textContent).toContain('65535:666');

		const optionBtn = listbox.querySelector('button')!;
		await fireEvent.mouseDown(optionBtn);
		expect(paramInput.value).toBe('65535:666');

		const status = container.querySelector('p[aria-live="polite"]')!;
		expect(status.textContent).toContain('BLACKHOLE');
		expect(status.textContent).toContain('Drop traffic to prefix');
	});

	it('supports quick-action pills, inline clear button, and Copy CLI command button', async () => {
		const writeText = vi.fn().mockResolvedValue(undefined);
		Object.defineProperty(navigator, 'clipboard', {
			value: { writeText },
			configurable: true
		});

		const { getByLabelText, getByRole } = render(CommandDock);
		await fireEvent.click(getByRole('button', { name: 'Traceroute' }));
		expect((getByLabelText('Action') as HTMLSelectElement).value).toBe('traceroute');

		const paramInput = getByLabelText('Parameter') as HTMLInputElement;
		await fireEvent.input(paramInput, { target: { value: '8.8.8.8' } });

		await fireEvent.click(getByRole('button', { name: 'Copy CLI command' }));
		expect(writeText).toHaveBeenCalledTimes(1);
		expect(writeText.mock.calls[0][0]).toContain('lg-cli traceroute');
		expect(writeText.mock.calls[0][0]).toContain('ams-01 8.8.8.8');

		await fireEvent.click(getByRole('button', { name: 'Clear parameter' }));
		expect(paramInput.value).toBe('');
	});

	it('defaults to bgp_route, offers smart mismatch switches, and shows Last results reopen pill', async () => {
		expect(get(command)).toBe('bgp_route');
		hasRun.set(true);
		hideSheet();

		const { getByLabelText, getByRole } = render(CommandDock);
		await fireEvent.click(getByRole('button', { name: 'Ping' }));
		const paramInput = getByLabelText('Parameter') as HTMLInputElement;

		await fireEvent.input(paramInput, { target: { value: '65535:666' } });
		await fireEvent.click(getByRole('button', { name: 'Switch to BGP Community' }));
		expect(get(command)).toBe('bgp_community');
		expect(paramInput.getAttribute('role')).toBe('combobox');
		expect(paramInput.getAttribute('aria-controls')).toBe('lg-comm-listbox');

		await fireEvent.click(getByRole('button', { name: 'Last results' }));
		expect(get(sheetState)).toBe('half');
	});

	it('merges custom and RFC community hints with group headers and provenance badges', async () => {
		const mockClient = {
			listCommunityDefinitions: vi.fn().mockResolvedValue(
				fromJson(Pb.ListCommunityDefinitionsResponseSchema, {
					definitions: []
				})
			)
		};
		vi.spyOn(grpc, 'LookingGlassClient').mockReturnValue(
			mockClient as unknown as ReturnType<typeof grpc.LookingGlassClient>
		);

		const { container, getByLabelText, findByRole } = render(CommandDock);
		await fireEvent.change(getByLabelText('Action'), { target: { value: 'bgp_community' } });

		const customEntries = Array.from({ length: 20 }, (_, i) =>
			fromJson(Pb.CommunityDefinitionEntrySchema, {
				name: `CUSTOM-${i + 1}`,
				displayLabel: `Custom ${i + 1}`,
				patternExample: `214503:1:${i + 1}`,
				exact: true,
				category: 'COMMUNITY_CATEGORY_INFORMATIONAL',
				description: `Custom community ${i + 1}`,
				sourceKind: 'COMMUNITY_SOURCE_KIND_LOCAL',
				type: 'COMMUNITY_TYPE_LARGE'
			})
		);
		const rfcEntries = [
			fromJson(Pb.CommunityDefinitionEntrySchema, {
				name: 'BLACKHOLE',
				displayLabel: 'BLACKHOLE',
				patternExample: '65535:666',
				exact: true,
				category: 'COMMUNITY_CATEGORY_ACTION',
				description: 'Drop traffic to prefix (RFC 7999)',
				sourceKind: 'COMMUNITY_SOURCE_KIND_WELL_KNOWN',
				type: 'COMMUNITY_TYPE_REGULAR'
			}),
			fromJson(Pb.CommunityDefinitionEntrySchema, {
				name: 'NO_EXPORT',
				displayLabel: 'NO_EXPORT',
				patternExample: '65535:65281',
				exact: true,
				category: 'COMMUNITY_CATEGORY_ACTION',
				description: 'Do not advertise outside local AS (RFC 1997)',
				sourceKind: 'COMMUNITY_SOURCE_KIND_WELL_KNOWN',
				type: 'COMMUNITY_TYPE_REGULAR'
			})
		];

		communityCatalog.set([...customEntries, ...rfcEntries]);

		const paramInput = getByLabelText('Parameter') as HTMLInputElement;
		await fireEvent.focus(paramInput);

		const listbox = await findByRole('listbox', { name: 'Community suggestions' });
		expect(listbox.textContent).toContain('Custom');
		expect(listbox.textContent).toContain('RFC / IANA Well-Known');
		expect(listbox.textContent).toContain('Local');
		expect(listbox.textContent).toContain('IANA');
		expect(listbox.textContent).toContain('214503:1:20');
		expect(listbox.textContent).toContain('65535:666');
		expect(listbox.textContent).toContain('65535:65281');

		await fireEvent.input(paramInput, { target: { value: '65535:666' } });
		const status = container.querySelector('p[aria-live="polite"]')!;
		expect(status.textContent).toContain('BLACKHOLE');
	});

	it('shows compact selected-routers popover and auto-collapses when ResultsSheet is full', async () => {
		routers.set([
			fromJson(Pb.RouterSchema, {
				id: '1',
				name: 'ams-01',
				location: 'ams',
				health: { healthy: true }
			}),
			fromJson(Pb.RouterSchema, {
				id: '2',
				name: 'fra-01',
				location: 'fra',
				health: { healthy: true }
			})
		]);
		selectMany([1n, 2n]);

		const { findByRole, findByTitle, getByRole, queryByRole } = render(CommandDock);
		const trigger = getByRole('button', { name: /2 routers/i });
		await fireEvent.click(trigger);

		const popover = await findByRole('dialog', { name: 'Selected routers' });
		expect(popover.textContent).toContain('ams-01');
		expect(popover.textContent).toContain('fra-01');

		await fireEvent.click(getByRole('button', { name: 'Clear all' }));
		expect(queryByRole('dialog', { name: 'Selected routers' })).toBeNull();
		expect(getByRole('button', { name: /0 routers/i })).toBeTruthy();

		// Re-select and enter full sheet mode
		selectMany([1n]);
		setSheetState('full');
		collapseDock();
		const expandBtn = await findByTitle('Expand query bar (⌘K)');
		await fireEvent.click(expandBtn);
		expect(getByRole('button', { name: 'Traceroute' })).toBeTruthy();
	});
});
