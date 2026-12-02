import { fromJson } from '@bufbuild/protobuf';
import { fireEvent, render } from '@testing-library/svelte';
import { beforeEach, describe, expect, it } from 'vitest';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import { _resetCommunitiesStore } from '$lib/stores/communities';
import DiffBGPPathsView from './DiffBGPPathsView.svelte';

describe('DiffBGPPathsView', () => {
	beforeEach(() => {
		_resetCommunitiesStore();
	});

	it('displays Prefix, Peer, and Communities columns and detects community/best-path diffs', () => {
		const oldPaths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.1',
					peerAsn: 64496,
					peerIp: '192.0.2.1',
					best: true,
					communities: ['64496:1']
				}
			]
		});
		const newPaths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.1',
					peerAsn: 64496,
					peerIp: '192.0.2.1',
					best: false,
					communities: ['64496:2']
				}
			]
		});

		const { container } = render(DiffBGPPathsView, { oldPaths, newPaths });
		const headers = Array.from(container.querySelectorAll('thead th'), (th) =>
			th.textContent!.trim()
		);
		expect(headers).toContain('Prefix');
		expect(headers).toContain('Peer');
		expect(headers).toContain('Communities');

		const rowText = container.querySelector('tbody tr')!.textContent!.replace(/\s+/g, ' ').trim();
		expect(rowText).toContain('~');
		expect(rowText).toContain('203.0.113.0/24');
		expect(rowText).toContain('AS64496 192.0.2.1');
		expect(rowText).toContain('64496:1');
		expect(rowText).toContain('64496:2');
	});

	it('renders set-level decoded community diffs and supports Decoded/Raw toggle', async () => {
		const oldPaths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.1',
					peerAsn: 64496,
					peerIp: '192.0.2.1',
					communities: ['65535:65281', '65535:666']
				}
			],
			communityMetadata: {
				'65535:65281': {
					raw: '65535:65281',
					name: 'NO_EXPORT',
					displayLabel: 'NO_EXPORT',
					category: 'COMMUNITY_CATEGORY_ACTION'
				},
				'65535:666': {
					raw: '65535:666',
					name: 'BLACKHOLE',
					displayLabel: 'BLACKHOLE',
					category: 'COMMUNITY_CATEGORY_ACTION'
				}
			}
		});
		const newPaths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.1',
					peerAsn: 64496,
					peerIp: '192.0.2.1',
					communities: ['65535:65281', '65535:0']
				}
			],
			communityMetadata: {
				'65535:65281': {
					raw: '65535:65281',
					name: 'NO_EXPORT',
					displayLabel: 'NO_EXPORT',
					category: 'COMMUNITY_CATEGORY_ACTION'
				},
				'65535:0': {
					raw: '65535:0',
					name: 'GRACEFUL_SHUTDOWN',
					displayLabel: 'GRACEFUL_SHUTDOWN',
					category: 'COMMUNITY_CATEGORY_ACTION'
				}
			}
		});

		const { container, getByRole } = render(DiffBGPPathsView, { oldPaths, newPaths });
		const rowText = container.querySelector('tbody tr')!.textContent!.replace(/\s+/g, ' ');
		expect(rowText).toContain('-BLACKHOLE');
		expect(rowText).toContain('+GRACEFUL_SHUTDOWN');
		expect(rowText).toContain('NO_EXPORT');

		await fireEvent.click(getByRole('button', { name: 'Numeric' }));
		const rawRowText = container.querySelector('tbody tr')!.textContent!.replace(/\s+/g, ' ');
		expect(rawRowText).toContain('-65535:666');
		expect(rawRowText).toContain('+65535:0');
	});

	it('filters to changed paths only via Changes only toggle', async () => {
		const oldPaths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{ prefix: '198.51.100.0/24', nexthop: '192.0.2.1', peerAsn: 64496, peerIp: '192.0.2.1' },
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.2',
					peerAsn: 64497,
					peerIp: '192.0.2.2',
					med: 10
				}
			]
		});
		const newPaths = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{ prefix: '198.51.100.0/24', nexthop: '192.0.2.1', peerAsn: 64496, peerIp: '192.0.2.1' },
				{
					prefix: '203.0.113.0/24',
					nexthop: '192.0.2.2',
					peerAsn: 64497,
					peerIp: '192.0.2.2',
					med: 20
				}
			]
		});

		const { container, getByRole } = render(DiffBGPPathsView, { oldPaths, newPaths });
		expect(container.textContent).toContain('198.51.100.0/24');
		await fireEvent.click(getByRole('button', { name: 'Changes only' }));
		expect(container.textContent).not.toContain('198.51.100.0/24');
		expect(container.textContent).toContain('203.0.113.0/24');
	});
});
