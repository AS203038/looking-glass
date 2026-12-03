import { derived, get, writable, type Readable, type Writable } from 'svelte/store';
import { browser } from '$app/env';

export type Mode = 'light' | 'dark';
export type ThemePreference = 'system' | 'light' | 'dark';

const STORAGE_KEY = 'lg-mode';
const THEME_COLOR_LIGHT = '#eff1f5';
const THEME_COLOR_DARK = '#1e1e2e';

function resolveInitialPreference(): ThemePreference {
	if (!browser) return 'system';
	try {
		const stored = localStorage.getItem(STORAGE_KEY);
		if (stored === 'light' || stored === 'dark' || stored === 'system') return stored;
	} catch {
		/* ignore */
	}
	return 'system';
}

function readSystemDark(): boolean {
	if (!browser || typeof window.matchMedia !== 'function') return true;
	return window.matchMedia('(prefers-color-scheme: dark)').matches;
}

const systemDark = writable<boolean>(readSystemDark());

/** Reactive store carrying the user's explicit theme preference ('system' | 'light' | 'dark'). */
export const preference: Writable<ThemePreference> = writable<ThemePreference>(
	resolveInitialPreference()
);

/** Reactive store carrying the effective resolved colour mode ('light' | 'dark'). */
export const mode: Readable<Mode> = derived([preference, systemDark], ([$pref, $sysDark]): Mode => {
	if ($pref === 'light' || $pref === 'dark') return $pref;
	return $sysDark ? 'dark' : 'light';
});

function apply(resolved: Mode) {
	if (!browser) return;
	const isDark = resolved === 'dark';
	document.documentElement.classList.toggle('dark', isDark);
	const color = isDark ? THEME_COLOR_DARK : THEME_COLOR_LIGHT;
	for (const meta of document.querySelectorAll('meta[name="theme-color"]')) {
		meta.setAttribute('content', color);
	}
}

if (browser) {
	if (typeof window.matchMedia === 'function') {
		const mq = window.matchMedia('(prefers-color-scheme: dark)');
		const onChange = (e: MediaQueryListEvent) => systemDark.set(e.matches);
		mq.addEventListener('change', onChange);
	}

	mode.subscribe((m) => {
		apply(m);
	});

	preference.subscribe((p) => {
		try {
			localStorage.setItem(STORAGE_KEY, p);
		} catch {
			/* localStorage unavailable */
		}
	});
}

/** Cycles theme preference: system → light → dark → system. */
export function cyclePreference() {
	preference.update((p) => {
		if (p === 'system') return 'light';
		if (p === 'light') return 'dark';
		return 'system';
	});
}

/** Toggles between light and dark mode explicitly. */
export function toggleMode() {
	const current = get(mode);
	preference.set(current === 'dark' ? 'light' : 'dark');
}
