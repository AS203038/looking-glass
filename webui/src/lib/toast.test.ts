import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { get } from 'svelte/store';
import { clearToasts, dismissToast, pushToast, toasts } from './toast';

describe('toast store', () => {
	beforeEach(() => {
		vi.useFakeTimers();
		clearToasts();
	});

	afterEach(() => {
		clearToasts();
		vi.useRealTimers();
	});

	it('auto-dismisses after ttl and cancels timer on manual dismiss', () => {
		const id1 = pushToast({ kind: 'info', title: 'First', ttl: 1000 });
		const id2 = pushToast({ kind: 'success', title: 'Second', ttl: 2000 });
		expect(get(toasts)).toHaveLength(2);

		dismissToast(id1);
		expect(get(toasts).map((t) => t.id)).toEqual([id2]);

		vi.advanceTimersByTime(2000);
		expect(get(toasts)).toHaveLength(0);
	});

	it('caps visible toasts at 5 and evicts the oldest', () => {
		for (let i = 1; i <= 7; i++) {
			pushToast({ kind: 'info', title: `Toast ${i}`, ttl: 0 });
		}
		expect(get(toasts).map((t) => t.title)).toEqual([
			'Toast 3',
			'Toast 4',
			'Toast 5',
			'Toast 6',
			'Toast 7'
		]);
	});

	it('stores optional interactive action payloads on toasts', () => {
		const onClick = vi.fn();
		pushToast({
			kind: 'info',
			title: 'Query ready',
			action: { label: 'Run', onClick }
		});
		const items = get(toasts);
		expect(items).toHaveLength(1);
		expect(items[0].action?.label).toBe('Run');
		items[0].action?.onClick();
		expect(onClick).toHaveBeenCalledOnce();
	});

	it('replaces existing toast in place when dedupeKey matches and refreshes its timer', () => {
		pushToast({
			kind: 'info',
			title: 'Query ready',
			message: 'ping 1.1.1.1',
			dedupeKey: 'pivot-ready',
			ttl: 1000
		});
		vi.advanceTimersByTime(700);
		pushToast({
			kind: 'info',
			title: 'Query ready',
			message: 'bgp_route 8.8.8.0/24',
			dedupeKey: 'pivot-ready',
			ttl: 1000
		});

		const items = get(toasts);
		expect(items).toHaveLength(1);
		expect(items[0].message).toBe('bgp_route 8.8.8.0/24');

		vi.advanceTimersByTime(500);
		expect(get(toasts)).toHaveLength(1);

		vi.advanceTimersByTime(600);
		expect(get(toasts)).toHaveLength(0);
	});
});
