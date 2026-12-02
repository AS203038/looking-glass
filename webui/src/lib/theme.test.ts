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

describe('theme store', () => {
	let metas: HTMLMetaElement[] = [];

	beforeEach(() => {
		vi.resetModules();
		localStorage.clear();
		document.documentElement.classList.remove('dark');
		metas = installThemeColorMetas();
		window.matchMedia = vi.fn().mockImplementation(() => ({
			matches: false,
			media: '(prefers-color-scheme: dark)',
			onchange: null,
			addListener: vi.fn(),
			removeListener: vi.fn(),
			addEventListener: vi.fn(),
			removeEventListener: vi.fn(),
			dispatchEvent: vi.fn()
		}));
	});

	afterEach(() => {
		for (const m of metas) m.remove();
		metas = [];
		document.documentElement.classList.remove('dark');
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
});
