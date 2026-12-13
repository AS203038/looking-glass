import { tick } from 'svelte';
import { derived, get, writable, type Readable, type Writable } from 'svelte/store';
import { browser } from '$app/env';
import { prefersReducedMotion } from '$lib/motion';

export type Mode = 'light' | 'dark';
export type ThemePreference = 'system' | 'light' | 'dark';

const STORAGE_KEY = 'lg-mode';
const THEME_COLOR_LIGHT = '#eff1f5';
const THEME_COLOR_DARK = '#1e1e2e';
const TRANSITION_CLASS = 'theme-transitioning';
const TRANSITION_CLEANUP_MS = 280;

let initialized = false;
let appliedMode: Mode | null = null;
let activeTransition: ViewTransition | null = null;
let fallbackTimer: ReturnType<typeof setTimeout> | null = null;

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

function applyDom(resolved: Mode) {
	const isDark = resolved === 'dark';
	document.documentElement.classList.toggle('dark', isDark);
	const color = isDark ? THEME_COLOR_DARK : THEME_COLOR_LIGHT;
	for (const meta of document.querySelectorAll('meta[name="theme-color"]')) {
		meta.setAttribute('content', color);
	}
}

function clearFallbackTransition() {
	if (fallbackTimer !== null) {
		clearTimeout(fallbackTimer);
		fallbackTimer = null;
	}
	document.documentElement.classList.remove(TRANSITION_CLASS);
}

function skipActiveTransition() {
	if (!activeTransition) return;
	try {
		activeTransition.skipTransition();
	} catch {
		/* transition already finished or aborted */
	}
	activeTransition = null;
}

function applyWithCssFallback(resolved: Mode) {
	clearFallbackTransition();
	document.documentElement.classList.add(TRANSITION_CLASS);
	applyDom(resolved);
	fallbackTimer = setTimeout(() => {
		document.documentElement.classList.remove(TRANSITION_CLASS);
		fallbackTimer = null;
	}, TRANSITION_CLEANUP_MS);
}

function apply(resolved: Mode) {
	if (!browser) return;
	if (!initialized) {
		initialized = true;
		appliedMode = resolved;
		applyDom(resolved);
		return;
	}
	if (appliedMode === resolved) return;
	appliedMode = resolved;

	if (prefersReducedMotion() || document.visibilityState === 'hidden') {
		skipActiveTransition();
		clearFallbackTransition();
		applyDom(resolved);
		return;
	}

	if (typeof document.startViewTransition === 'function') {
		clearFallbackTransition();
		skipActiveTransition();
		try {
			const transition = document.startViewTransition(async () => {
				applyDom(resolved);
				await tick();
			});
			activeTransition = transition;
			transition.finished
				.catch(() => {
					/* transition skipped or aborted */
				})
				.finally(() => {
					if (activeTransition === transition) {
						activeTransition = null;
					}
				});
			return;
		} catch {
			activeTransition = null;
		}
	}

	applyWithCssFallback(resolved);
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
