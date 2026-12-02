import { fromJson } from '@bufbuild/protobuf';
import { fireEvent, render } from '@testing-library/svelte';
import { describe, expect, it } from 'vitest';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import BGPSummaryView from './BGPSummaryView.svelte';

describe('BGPSummaryView', () => {
	it('gives a state with a reason the color of the state', () => {
		const states = [
			'established',
			'idle',
			'idle (removal in progress)',
			'idle(noif)',
			'active',
			'unknown'
		];
		const summary = fromJson(Pb.BGPSummaryParsedSchema, {
			peers: states.map((state, i) => ({ peerIp: `192.0.2.${i + 1}`, state }))
		});
		const { container } = render(BGPSummaryView, { summary });
		const badges = Array.from(container.querySelectorAll('tbody .lg-badge'), (b) => [
			b.textContent!.trim(),
			b.classList.contains('lg-badge-success')
				? 'success'
				: b.classList.contains('lg-badge-warning')
					? 'warning'
					: b.classList.contains('lg-badge-info')
						? 'info'
						: 'danger'
		]);
		expect(badges).toEqual([
			['established', 'success'],
			['idle', 'warning'],
			['idle (removal in progress)', 'warning'],
			['idle(noif)', 'warning'],
			['active', 'info'],
			['unknown', 'danger']
		]);
	});

	it('filters peers by state pills and clears empty filter states', async () => {
		const summary = fromJson(Pb.BGPSummaryParsedSchema, {
			peers: [
				{ peerIp: '192.0.2.1', peerAsn: 65001, state: 'established' },
				{ peerIp: '192.0.2.2', peerAsn: 65002, state: 'idle' }
			]
		});
		const { container, getByLabelText, getByRole } = render(BGPSummaryView, { summary });

		await fireEvent.click(getByRole('button', { name: 'Down (1)' }));
		expect(container.textContent).toContain('192.0.2.2');
		expect(container.textContent).not.toContain('192.0.2.1');

		await fireEvent.input(getByLabelText('Filter BGP peers'), { target: { value: 'missing' } });
		await fireEvent.click(getByRole('button', { name: 'Clear filters' }));
		expect(container.textContent).toContain('192.0.2.1');
		expect(container.textContent).toContain('192.0.2.2');
	});
});
