import { fromJson } from '@bufbuild/protobuf';
import { fireEvent, render } from '@testing-library/svelte';
import { describe, expect, it } from 'vitest';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import TracerouteView from './TracerouteView.svelte';

describe('TracerouteView', () => {
	it('aligns each ECMP responder 1:1 with its own RTTs, ASNs, and MPLS stack', () => {
		const tp = fromJson(Pb.TracerouteParsedSchema, {
			target: '74.241.198.254',
			hops: [
				{
					ttl: 9,
					probes: [
						{ ip: '51.10.41.25', hostname: '51.10.41.25', rttMs: 5.1 },
						{ ip: '51.10.40.235', hostname: '51.10.40.235', rttMs: 5.0 },
						{ ip: '51.10.41.25', hostname: '51.10.41.25', rttMs: 5.1 }
					]
				},
				{
					ttl: 11,
					probes: [
						{ rttMs: 0 },
						{
							ip: '51.10.45.85',
							hostname: '51.10.45.85',
							rttMs: 5.398,
							mplsLabels: [{ label: 19235, exp: 1, bottomOfStack: true, ttl: 1 }]
						},
						{ rttMs: 0 }
					]
				},
				{
					ttl: 12,
					probes: [
						{
							ip: '51.10.39.140',
							hostname: '51.10.39.140',
							rttMs: 5.678,
							mplsLabels: [{ label: 23868, exp: 1, bottomOfStack: true, ttl: 1 }]
						},
						{ ip: '51.10.36.40', hostname: '51.10.36.40', rttMs: 4.642, asn: 8075 },
						{
							ip: '51.10.27.44',
							hostname: '51.10.27.44',
							rttMs: 106.666,
							annotations: ['!H'],
							mplsLabels: [
								{ label: 24399, exp: 1, bottomOfStack: false, ttl: 1 },
								{ label: 19237, exp: 1, bottomOfStack: true, ttl: 1 }
							]
						}
					]
				},
				{ ttl: 13, probes: [{ rttMs: 0 }, { rttMs: 0 }, { rttMs: 0 }] }
			]
		});
		const { container } = render(TracerouteView, { tp });
		const rows = Array.from(container.querySelectorAll('tbody tr'), (tr) =>
			Array.from(tr.querySelectorAll('td'), (td) => td.textContent!.replace(/\s+/g, ' ').trim())
		);
		expect(rows).toEqual([
			['9', '51.10.41.25', '5.1 ms 5.1 ms'],
			['↳', '51.10.40.235', '5 ms'],
			['11', '51.10.45.85 MPLS 19235 2×*', '5.398 ms'],
			['12', '51.10.39.140 MPLS 23868', '5.678 ms'],
			['↳', '51.10.36.40 AS8075', '4.642 ms'],
			['↳', '51.10.27.44 MPLS 24399 → 19237', '106.666 ms !H'],
			['13', '*', '* * *']
		]);
		const mplsBadge = container.querySelector('[title*="L=24399 E=1 S=0 T=1"]');
		expect(mplsBadge).not.toBeNull();
	});

	it('deduplicates hostname when equal to IP, shows hostname when distinct, and collapses trailing timeouts', async () => {
		const tp = fromJson(Pb.TracerouteParsedSchema, {
			hops: [
				{ ttl: 1, probes: [{ ip: '10.0.0.254', hostname: 'gw.example', rttMs: 0 }, { rttMs: 0 }] },
				{ ttl: 2, probes: [{ rttMs: 0 }, { rttMs: 0 }, { rttMs: 0 }] },
				{ ttl: 3, probes: [{ rttMs: 0 }, { rttMs: 0 }, { rttMs: 0 }] },
				{ ttl: 4, probes: [{ rttMs: 0 }, { rttMs: 0 }, { rttMs: 0 }] }
			]
		});
		const { container, getByRole } = render(TracerouteView, { tp });
		const collapsed = Array.from(container.querySelectorAll('tbody tr'), (tr) =>
			Array.from(tr.querySelectorAll('td'), (td) => td.textContent!.replace(/\s+/g, ' ').trim())
		);
		expect(collapsed).toEqual([
			['1', 'gw.example 10.0.0.254 1×*', '0 ms'],
			['2–4', '* * * · 3 timed-out hops', 'Show all']
		]);

		await fireEvent.click(getByRole('button', { name: 'Show all' }));
		const expanded = Array.from(container.querySelectorAll('tbody tr'), (tr) =>
			Array.from(tr.querySelectorAll('td'), (td) => td.textContent!.replace(/\s+/g, ' ').trim())
		);
		expect(expanded).toHaveLength(5);
		expect(expanded[1]).toEqual(['2', '*', '* * *']);
		expect(expanded[3]).toEqual(['4', '*', '* * *']);
	});
});
