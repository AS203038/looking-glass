import { fromBinary, fromJson, toBinary, type JsonObject } from '@bufbuild/protobuf';
import { fireEvent, render } from '@testing-library/svelte';
import { describe, expect, it } from 'vitest';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import DiffTracerouteView from './DiffTracerouteView.svelte';

// The client uses the binary format, so each rtt_ms arrives as a float32.
const traceroute = (hops: JsonObject[]) =>
	fromBinary(
		Pb.TracerouteParsedSchema,
		toBinary(Pb.TracerouteParsedSchema, fromJson(Pb.TracerouteParsedSchema, { hops }))
	);

// Returns the RTT cell of each body row, one span after the other.
function renderRtts(oldHops: JsonObject[], newHops: JsonObject[]): string[] {
	const { container } = render(DiffTracerouteView, {
		oldTp: traceroute(oldHops),
		newTp: traceroute(newHops)
	});
	return Array.from(container.querySelectorAll('tbody tr td:last-child'), (td) =>
		Array.from(td.querySelectorAll('span'), (s) => s.textContent).join(' ')
	);
}

describe('DiffTracerouteView', () => {
	it('shows each RTT as the router printed it', () => {
		const hop1: JsonObject = {
			ttl: 1,
			probes: [{ ip: '192.0.2.1', rttMs: 0.682 }, { rttMs: 0.514 }]
		};
		const rtts = renderRtts(
			[hop1, { ttl: 2, probes: [{ ip: '198.51.100.1', rttMs: 2505.862 }] }],
			[hop1, { ttl: 2, probes: [{ ip: '198.51.100.1', rttMs: 2505.863 }, { rttMs: 0 }] }]
		);
		expect(rtts).toEqual(['0.682 ms 0.514 ms', '2505.862 ms 2505.863 ms *']);
	});

	it('shows a reply with an RTT of 0 as an RTT, not as a lost probe', () => {
		const hop1: JsonObject = { ttl: 1, probes: [{ ip: '10.0.0.254', rttMs: 0 }, { rttMs: 0 }] };
		const rtts = renderRtts(
			[hop1, { ttl: 2, probes: [{ ip: '198.51.100.1', rttMs: 0 }] }],
			[hop1, { ttl: 2, probes: [{ ip: '198.51.100.2', rttMs: 0 }] }]
		);
		expect(rtts).toEqual(['0 ms *', '0 ms 0 ms']);
	});

	it('marks a hop changed when MPLS labels differ and renders MPLS badges', () => {
		const { container } = render(DiffTracerouteView, {
			oldTp: traceroute([
				{
					ttl: 1,
					probes: [
						{
							ip: '198.51.100.1',
							rttMs: 5.1,
							mplsLabels: [{ label: 1000, exp: 0, bottomOfStack: true, ttl: 1 }]
						}
					]
				}
			]),
			newTp: traceroute([
				{
					ttl: 1,
					probes: [
						{
							ip: '198.51.100.1',
							rttMs: 5.1,
							mplsLabels: [{ label: 2000, exp: 0, bottomOfStack: true, ttl: 1 }]
						}
					]
				}
			])
		});
		const row = container.querySelector('tbody tr')!;
		expect(row.textContent).toContain('~');
		expect(row.textContent).toContain('MPLS 1000');
		expect(row.textContent).toContain('MPLS 2000');
	});

	it('filters out unchanged hops when Changes only is toggled', async () => {
		const hop1: JsonObject = { ttl: 1, probes: [{ ip: '192.0.2.1', rttMs: 1.0 }] };
		const { container, getByRole } = render(DiffTracerouteView, {
			oldTp: traceroute([hop1, { ttl: 2, probes: [{ ip: '198.51.100.1', rttMs: 2.0 }] }]),
			newTp: traceroute([hop1, { ttl: 2, probes: [{ ip: '198.51.100.2', rttMs: 3.0 }] }])
		});

		expect(container.textContent).toContain('192.0.2.1');
		await fireEvent.click(getByRole('button', { name: 'Changes only' }));
		expect(container.textContent).not.toContain('192.0.2.1');
		expect(container.textContent).toContain('198.51.100.2');
	});
});
