import { writable, get } from 'svelte/store';
import { browser } from '$app/env';

export type SheetState = 'hidden' | 'peek' | 'half' | 'full';

const STATE_STORAGE_KEY = 'lg-sheet-state';

/** Pixels reserved above the sheet (header + breathing strip). */
export const HEADER_RESERVED_PX = 56 + 16;

const DEFAULT_DOCK_HEIGHT = 120;

function readPersistedState(): SheetState | null {
	if (!browser) return null;
	try {
		const raw = localStorage.getItem(STATE_STORAGE_KEY);
		if (raw === 'half' || raw === 'full' || raw === 'peek') return raw as SheetState;
		return null;
	} catch {
		return null;
	}
}

/** Current sheet state. */
export const sheetState = writable<SheetState>('hidden');

/** The user's preferred state when expanded. */
export const userPreferredState = writable<SheetState>(readPersistedState() ?? 'half');

/** Live dock height in pixels, fed by a ResizeObserver in CommandDock. */
export const dockHeight = writable<number>(DEFAULT_DOCK_HEIGHT);

/** Whether the CommandDock is temporarily expanded while the sheet is in full mode. */
export const dockExpandedInFull = writable<boolean>(false);

if (browser) {
	userPreferredState.subscribe((s) => {
		try {
			if (s !== 'hidden') localStorage.setItem(STATE_STORAGE_KEY, s);
		} catch {
			/* localStorage unavailable */
		}
	});
}

/** Toggles cleanly between peek and the user's preferred expanded state (half or full). */
export function toggleSheet() {
	sheetState.update((s) => {
		const pref = get(userPreferredState);
		const expanded = pref === 'full' ? 'full' : 'half';
		if (s === 'hidden' || s === 'peek') return expanded;
		return 'peek';
	});
}

/** Sets the sheet state explicitly. */
export function setSheetState(state: SheetState) {
	sheetState.set(state);
	if (state === 'full') {
		dockExpandedInFull.set(false);
	}
	if (state === 'half' || state === 'full') {
		userPreferredState.set(state);
	}
}

/** Expands the CommandDock while the sheet is maximized. */
export function expandDock() {
	dockExpandedInFull.set(true);
}

/** Collapses the CommandDock back into its slim summary bar while the sheet is maximized. */
export function collapseDock() {
	dockExpandedInFull.set(false);
}

/** Sets the sheet state to peek. */
export function peekSheet() {
	sheetState.set('peek');
}

/** Sets the sheet state to hidden. */
export function hideSheet() {
	sheetState.set('hidden');
}

/** Called by run() to expand the sheet to preferred state. */
export function onRunStarted() {
	const pref = get(userPreferredState);
	const next = pref === 'hidden' || pref === 'peek' ? 'half' : pref;
	if (next === 'full') {
		dockExpandedInFull.set(false);
	}
	sheetState.set(next);
}

/** Returns the maximum height the sheet can occupy. */
export function maxHeight(viewportHeight?: number, dockPx?: number): number {
	const vh = viewportHeight ?? (browser ? window.innerHeight : 992);
	const dh = dockPx ?? get(dockHeight);
	return Math.max(200, vh - HEADER_RESERVED_PX - dh);
}
