import { fromJson } from '@bufbuild/protobuf';
import { fireEvent, render } from '@testing-library/svelte';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import { _resetCommunitiesStore } from '$lib/stores/communities';
import { _resetQuery, command, parameter } from '$lib/stores/query';
import { get } from 'svelte/store';
import BGPPathsView from './BGPPathsView.svelte';

describe('BGPPathsView', () => {
	beforeEach(() => {
		_resetCommunitiesStore();
		_resetQuery();
	});

	it('renders duplicate communities without key collisions and shows origin and age', () => {
		const paths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.1',
					asPath: [64496],
					origin: 'igp',
					ageSeconds: '90',
					communities: ['64496:100', '64496:100'],
					largeCommunities: ['64496:1:2', '64496:1:2'],
					best: true
				}
			]
		});
		const { container } = render(BGPPathsView, { paths });
		const text = container.textContent!.replace(/\s+/g, ' ');
		expect(text).toContain('203.0.113.0/24');
		expect(text).toContain('64496:100');
		expect(text).toContain('64496:1:2');
		expect(text).toContain('1m');
	});

	it('renders Load more routes button when nextPageToken is set', async () => {
		const onLoadMore = vi.fn();
		const paths = fromJson(Pb.BGPPathsSchema, {
			paths: [{ prefix: '203.0.113.0/24', nexthop: '192.0.2.1' }]
		});
		const { getByRole } = render(BGPPathsView, {
			paths,
			nextPageToken: '50',
			onLoadMore
		});
		await fireEvent.click(getByRole('button', { name: 'Load more routes' }));
		expect(onLoadMore).toHaveBeenCalledOnce();
	});

	it('decodes communities by default, keeps unknown raw, supports Decoded/Raw toggle, filter, popover, and raw pivot', async () => {
		const paths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.1',
					communities: ['65535:666', '64499:77'],
					largeCommunities: ['64497:4:64496']
				},
				{
					prefix: '198.51.100.0/24',
					nexthop: '192.0.2.2',
					communities: ['64499:88']
				}
			],
			communityMetadata: {
				'65535:666': {
					raw: '65535:666',
					name: 'BLACKHOLE',
					displayLabel: 'BLACKHOLE',
					category: 'COMMUNITY_CATEGORY_ACTION',
					description: 'Discard traffic',
					ownerAsn: 65535,
					ownerOrg: 'IANA',
					sourceKind: 'COMMUNITY_SOURCE_KIND_WELL_KNOWN',
					type: 'COMMUNITY_TYPE_REGULAR'
				},
				'64497:4:64496': {
					raw: '64497:4:64496',
					name: 'RFC8195-NOEXPORT-ASN',
					displayLabel: 'ASN-No-Export: 64496',
					category: 'COMMUNITY_CATEGORY_ACTION',
					description: 'Do not export route to ASN',
					fields: [
						{ name: 'Function', rawValue: '4', description: 'ASN-No-Export' },
						{ name: 'ASN', rawValue: '64496', description: '64496' }
					],
					ownerAsn: 64497,
					ownerOrg: 'Example.net',
					sourceUri: 'https://example.net/peering/communities',
					sourceKind: 'COMMUNITY_SOURCE_KIND_LOCAL',
					type: 'COMMUNITY_TYPE_LARGE'
				}
			}
		});

		const { container, getByRole, getByLabelText, queryByRole } = render(BGPPathsView, { paths });
		const decodedText = container.textContent!.replace(/\s+/g, ' ');
		expect(decodedText).toContain('BLACKHOLE');
		expect(decodedText).toContain('ASN-No-Export: 64496');
		expect(decodedText).toContain('64499:77');

		// Hover opens rich decode popover portaled to document.body with field breakdown and provenance.
		const largeBtn = getByRole('button', { name: /ASN-No-Export: 64496/ });
		vi.spyOn(largeBtn, 'getBoundingClientRect').mockReturnValue({
			top: 120,
			bottom: 140,
			left: 200,
			right: 320,
			width: 120,
			height: 20,
			x: 200,
			y: 120,
			toJSON: () => ({})
		});
		await fireEvent.mouseEnter(largeBtn);
		const dialog = getByRole('dialog', { name: /Community ASN-No-Export: 64496/ });
		expect(dialog.parentElement).toBe(document.body);
		expect(dialog.style.top).toBe('146px');
		expect(dialog.style.left).toBe('200px');
		expect(dialog.textContent).toContain('Do not export route to ASN');
		expect(dialog.textContent).toContain('Function');
		expect(dialog.textContent).toContain('Example.net');

		// Click still pivots with the raw numeric value.
		await fireEvent.click(largeBtn);
		expect(get(command)).toBe('bgp_community');
		expect(get(parameter)).toBe('64497:4:64496');

		// Filter matches decoded meaning ("blackhole") and hides unrelated path.
		const filterInput = getByLabelText('Filter BGP paths');
		await fireEvent.input(filterInput, { target: { value: 'blackhole' } });
		expect(container.textContent).toContain('203.0.113.0/24');
		expect(container.textContent).not.toContain('198.51.100.0/24');

		// Toggle to Numeric shows numeric communities instead of decoded labels.
		await fireEvent.click(getByRole('button', { name: 'Numeric' }));
		expect(container.textContent).toContain('65535:666');
		expect(container.textContent).toContain('64497:4:64496');
		expect(queryByRole('dialog')).toBeTruthy();
	});

	it('filters by Best only, cycles 3-state sort with aria-sort, pivots on ASNs, and offers Clear filters on empty match', async () => {
		const paths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.1',
					med: 20,
					asPath: [64496, 203038],
					best: true
				},
				{
					prefix: '198.51.100.0/24',
					nexthop: '192.0.2.2',
					med: 10,
					asPath: [64497],
					best: false
				}
			]
		});
		const { container, getByLabelText, getByRole } = render(BGPPathsView, { paths });

		const medBtn = getByRole('button', { name: /^MED/ });
		const medTh = medBtn.closest('th')!;
		expect(medTh.getAttribute('aria-sort')).toBe('none');
		await fireEvent.click(medBtn);
		expect(medTh.getAttribute('aria-sort')).toBe('ascending');
		await fireEvent.click(medBtn);
		expect(medTh.getAttribute('aria-sort')).toBe('descending');
		await fireEvent.click(medBtn);
		expect(medTh.getAttribute('aria-sort')).toBe('none');

		await fireEvent.click(getByRole('button', { name: 'Best only' }));
		expect(container.textContent).toContain('203.0.113.0/24');
		expect(container.textContent).not.toContain('198.51.100.0/24');

		const asPathTd = getByRole('button', { name: '64496' }).closest('td')!;
		expect(asPathTd.textContent?.replace(/\s+/g, ' ').trim()).toBe('64496 203038');
		expect(asPathTd.textContent).not.toContain('64496203038');

		await fireEvent.click(getByRole('button', { name: '64496' }));
		expect(get(command)).toBe('bgp_aspath_regex');
		expect(get(parameter)).toBe('_64496_');

		await fireEvent.input(getByLabelText('Filter BGP paths'), { target: { value: 'no-match' } });
		await fireEvent.click(getByRole('button', { name: 'Clear filters' }));
		expect(container.textContent).toContain('198.51.100.0/24');
	});

	it('caps inline communities to 4 and reveals remaining communities in an overflow popover', async () => {
		const paths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.1',
					communities: ['65000:1', '65000:2', '65000:3', '65000:4', '65000:5', '65000:6']
				}
			]
		});
		const { container, findByRole, getByRole } = render(BGPPathsView, { paths });
		expect(container.textContent).toContain('65000:1');
		expect(container.textContent).toContain('65000:3');
		expect(container.textContent).not.toContain('65000:5');

		const moreBtn = getByRole('button', { name: '+3' });
		vi.spyOn(moreBtn, 'getBoundingClientRect').mockReturnValue({
			top: 100,
			bottom: 120,
			left: 400,
			right: 430,
			width: 30,
			height: 20,
			x: 400,
			y: 100,
			toJSON: () => ({})
		});
		await fireEvent.click(moreBtn);
		const dialog = await findByRole('dialog', { name: 'All path communities' });
		expect(dialog.parentElement).toBe(document.body);
		expect(dialog.style.top).toBe('126px');
		expect(dialog.style.left).toBe('400px');
		expect(dialog.textContent).toContain('65000:5');
		expect(dialog.textContent).toContain('65000:6');

		// Close and reopen near viewport bottom to verify upward flip via bottom anchor.
		await fireEvent.click(moreBtn);
		vi.spyOn(moreBtn, 'getBoundingClientRect').mockReturnValue({
			top: 720,
			bottom: 740,
			left: 400,
			right: 430,
			width: 30,
			height: 20,
			x: 400,
			y: 720,
			toJSON: () => ({})
		});
		Object.defineProperty(window, 'innerHeight', { value: 768, configurable: true });
		await fireEvent.click(moreBtn);
		const flipped = await findByRole('dialog', { name: 'All path communities' });
		expect(flipped.style.bottom).toBe('54px');
		expect(flipped.style.top).toBe('');
	});
});
