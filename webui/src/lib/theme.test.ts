import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { get } from 'svelte/store';

vi.mock('$app/env', () => ({ browser: true }));

function installThemeColorMetas() {
	const lightMeta = document.createElement('meta');
	lightMeta.setAttribute('name', 'theme-color');
	lightMeta.setAttribute('content', '#eff1f5');
	lightMeta.setAttribute('media', '(prefers-color-scheme: light)');

	const darkMeta = document.createElement('meta');
	darkMeta.setAttribute('name', 'theme-color');
	darkMeta.setAttribute('content', '#1e1e2e');
	darkMeta.setAttribute('media', '(prefers-color-scheme: dark)');

	document.head.append(lightMeta, darkMeta);
	return [lightMeta, darkMeta];
}

function mockMatchMedia(opts: { dark?: boolean; reducedMotion?: boolean } = {}) {
	window.matchMedia = vi.fn().mockImplementation((query: string) => {
		const matches =
			query === '(prefers-color-scheme: dark)'
				? Boolean(opts.dark)
				: query === '(prefers-reduced-motion: reduce)'
					? Boolean(opts.reducedMotion)
					: false;
		return {
			matches,
			media: query,
			onchange: null,
			addListener: vi.fn(),
			removeListener: vi.fn(),
			addEventListener: vi.fn(),
			removeEventListener: vi.fn(),
			dispatchEvent: vi.fn()
		} as MediaQueryList;
	});
}

function installViewTransitionMock() {
	const transitions: Array<{
		skipTransition: ReturnType<typeof vi.fn>;
		resolveFinished: () => void;
	}> = [];
	const startViewTransition = vi.fn((callback: () => Promise<void> | void) => {
		let resolveFinished!: () => void;
		let rejectFinished!: (reason?: unknown) => void;
		const finished = new Promise<void>((resolve, reject) => {
			resolveFinished = resolve;
			rejectFinished = reject;
		});
		const skipTransition = vi.fn(() => {
			rejectFinished(new Error('skipped'));
		});
		transitions.push({ skipTransition, resolveFinished });
		const updateCallbackDone = Promise.resolve(callback());
		return {
			finished,
			ready: Promise.resolve(),
			updateCallbackDone,
			types: new Set<string>(),
			skipTransition
		} as unknown as ViewTransition;
	});

	Object.defineProperty(document, 'startViewTransition', {
		configurable: true,
		writable: true,
		value: startViewTransition
	});

	return { startViewTransition, transitions };
}

describe('theme store', () => {
	let metas: HTMLMetaElement[] = [];
	const originalStartViewTransitionDesc = Object.getOwnPropertyDescriptor(
		document,
		'startViewTransition'
	);
	const originalVisibilityDesc = Object.getOwnPropertyDescriptor(document, 'visibilityState');

	beforeEach(() => {
		vi.resetModules();
		vi.useRealTimers();
		localStorage.clear();
		document.documentElement.classList.remove('dark', 'theme-transitioning');
		delete (document as { startViewTransition?: unknown }).startViewTransition;
		if (originalVisibilityDesc) {
			Object.defineProperty(document, 'visibilityState', originalVisibilityDesc);
		} else {
			delete (document as { visibilityState?: unknown }).visibilityState;
		}
		metas = installThemeColorMetas();
		mockMatchMedia();
	});

	afterEach(() => {
		vi.useRealTimers();
		for (const m of metas) m.remove();
		metas = [];
		document.documentElement.classList.remove('dark', 'theme-transitioning');
		if (originalStartViewTransitionDesc) {
			Object.defineProperty(document, 'startViewTransition', originalStartViewTransitionDesc);
		} else {
			delete (document as { startViewTransition?: unknown }).startViewTransition;
		}
		if (originalVisibilityDesc) {
			Object.defineProperty(document, 'visibilityState', originalVisibilityDesc);
		} else {
			delete (document as { visibilityState?: unknown }).visibilityState;
		}
		localStorage.clear();
	});

	it('updates html.dark and meta[name="theme-color"] across preference changes', async () => {
		const theme = await import('./theme');

		expect(get(theme.preference)).toBe('system');
		expect(get(theme.mode)).toBe('light');
		expect(document.documentElement.classList.contains('dark')).toBe(false);
		expect(metas.map((m) => m.getAttribute('content'))).toEqual(['#eff1f5', '#eff1f5']);

		theme.preference.set('dark');
		expect(get(theme.mode)).toBe('dark');
		expect(document.documentElement.classList.contains('dark')).toBe(true);
		expect(metas.map((m) => m.getAttribute('content'))).toEqual(['#1e1e2e', '#1e1e2e']);

		theme.toggleMode();
		expect(get(theme.preference)).toBe('light');
		expect(get(theme.mode)).toBe('light');
		expect(document.documentElement.classList.contains('dark')).toBe(false);
		expect(metas.map((m) => m.getAttribute('content'))).toEqual(['#eff1f5', '#eff1f5']);

		theme.cyclePreference();
		expect(get(theme.preference)).toBe('dark');
		expect(document.documentElement.classList.contains('dark')).toBe(true);
		expect(metas.map((m) => m.getAttribute('content'))).toEqual(['#1e1e2e', '#1e1e2e']);

		theme.cyclePreference();
		expect(get(theme.preference)).toBe('system');
		expect(get(theme.mode)).toBe('light');
		expect(metas.map((m) => m.getAttribute('content'))).toEqual(['#eff1f5', '#eff1f5']);
	});

	it('skips transitions on initial load and no-op preference changes', async () => {
		const { startViewTransition } = installViewTransitionMock();
		const theme = await import('./theme');

		expect(startViewTransition).not.toHaveBeenCalled();
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(false);

		// Switching from system (light OS) to explicit light does not alter resolved mode.
		theme.preference.set('light');
		expect(get(theme.mode)).toBe('light');
		expect(startViewTransition).not.toHaveBeenCalled();
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(false);
	});

	it('uses document.startViewTransition and skips active transition on rapid toggles', async () => {
		const { startViewTransition, transitions } = installViewTransitionMock();
		const theme = await import('./theme');

		theme.preference.set('dark');
		expect(startViewTransition).toHaveBeenCalledTimes(1);
		expect(document.documentElement.classList.contains('dark')).toBe(true);
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(false);

		theme.preference.set('light');
		expect(transitions[0].skipTransition).toHaveBeenCalledTimes(1);
		expect(startViewTransition).toHaveBeenCalledTimes(2);
		expect(document.documentElement.classList.contains('dark')).toBe(false);

		transitions[1].resolveFinished();
		await Promise.resolve();
	});

	it('falls back to html.theme-transitioning and cleans up after 280ms when View Transitions are unavailable', async () => {
		vi.useFakeTimers();
		const theme = await import('./theme');

		theme.preference.set('dark');
		expect(document.documentElement.classList.contains('dark')).toBe(true);
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(true);

		vi.advanceTimersByTime(200);
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(true);

		// Rapid toggle resets the 280ms cleanup timer.
		theme.preference.set('light');
		expect(document.documentElement.classList.contains('dark')).toBe(false);
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(true);

		vi.advanceTimersByTime(200);
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(true);

		vi.advanceTimersByTime(80);
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(false);
	});

	it('falls back to html.theme-transitioning when startViewTransition throws', async () => {
		vi.useFakeTimers();
		Object.defineProperty(document, 'startViewTransition', {
			configurable: true,
			writable: true,
			value: vi.fn(() => {
				throw new Error('unsupported');
			})
		});

		const theme = await import('./theme');
		theme.preference.set('dark');

		expect(document.documentElement.classList.contains('dark')).toBe(true);
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(true);

		vi.advanceTimersByTime(280);
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(false);
	});

	it('applies immediately without animation when reduced motion is preferred or tab is hidden', async () => {
		mockMatchMedia({ dark: false, reducedMotion: true });
		const firstMock = installViewTransitionMock();
		const themeReduced = await import('./theme');

		themeReduced.preference.set('dark');
		expect(document.documentElement.classList.contains('dark')).toBe(true);
		expect(firstMock.startViewTransition).not.toHaveBeenCalled();
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(false);

		vi.resetModules();
		document.documentElement.classList.remove('dark', 'theme-transitioning');
		mockMatchMedia({ dark: false, reducedMotion: false });
		const secondMock = installViewTransitionMock();
		Object.defineProperty(document, 'visibilityState', {
			configurable: true,
			get: () => 'hidden'
		});

		const themeHidden = await import('./theme');
		themeHidden.preference.set('dark');
		expect(document.documentElement.classList.contains('dark')).toBe(true);
		expect(secondMock.startViewTransition).not.toHaveBeenCalled();
		expect(document.documentElement.classList.contains('theme-transitioning')).toBe(false);
	});
});
