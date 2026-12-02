import { writable } from 'svelte/store';
import { browser } from '$app/env';
import { LookingGlassClient, Pb } from '$lib/grpc';

export type CommunityDisplayMode = 'decoded' | 'raw';

const STORAGE_KEY = 'lg:community-display';

function loadInitialMode(): CommunityDisplayMode {
	if (!browser) return 'decoded';
	try {
		const saved = window.localStorage.getItem(STORAGE_KEY);
		if (saved === 'raw' || saved === 'decoded') return saved;
	} catch {
		// ignore storage errors
	}
	return 'decoded';
}

export const communityDisplayMode = writable<CommunityDisplayMode>(loadInitialMode());

if (browser) {
	communityDisplayMode.subscribe((mode) => {
		try {
			window.localStorage.setItem(STORAGE_KEY, mode);
		} catch {
			// ignore storage errors
		}
	});
}

export const communityCatalog = writable<Pb.CommunityDefinitionEntry[]>([]);

let catalogLoaded = false;
let catalogInflight: Promise<void> | null = null;

/** Lazily loads the community definitions catalog once for CommandDock autocomplete. */
export async function ensureCommunityCatalog(): Promise<void> {
	if (catalogLoaded) return;
	if (catalogInflight) return catalogInflight;
	catalogInflight = (async () => {
		try {
			const res = await LookingGlassClient().listCommunityDefinitions({ limit: 200 });
			communityCatalog.set(res.definitions ?? []);
			catalogLoaded = true;
		} catch {
			// Silently degrade when backend is unavailable (e.g., offline or unit tests).
		} finally {
			catalogInflight = null;
		}
	})();
	return catalogInflight;
}

/** Formats category enum into a concise human label. */
export function communityCategoryLabel(cat: Pb.CommunityCategory): string {
	switch (cat) {
		case Pb.CommunityCategory.ACTION:
			return 'Action';
		case Pb.CommunityCategory.INFORMATIONAL:
			return 'Informational';
		default:
			return '';
	}
}

/** Formats sourceKind enum into a concise provenance badge label. */
export function communitySourceLabel(kind: Pb.CommunitySourceKind): string {
	switch (kind) {
		case Pb.CommunitySourceKind.LOCAL:
			return 'Local';
		case Pb.CommunitySourceKind.WELL_KNOWN:
			return 'IANA';
		case Pb.CommunitySourceKind.RPKI_CDR:
			return 'RPKI CDR';
		case Pb.CommunitySourceKind.WELL_KNOWN_URI:
			return 'Well-Known';
		default:
			return '';
	}
}

/** Returns concatenated lowercase searchable text for a community and optional metadata. */
export function communitySearchText(raw: string, meta?: Pb.BGPCommunityMeta): string {
	if (!meta) return raw.toLowerCase();
	const parts: string[] = [raw];
	if (meta.raw && meta.raw !== raw) parts.push(meta.raw);
	if (meta.name) parts.push(meta.name);
	if (meta.displayLabel) parts.push(meta.displayLabel);
	if (meta.description) parts.push(meta.description);
	if (meta.ownerOrg) parts.push(meta.ownerOrg);
	if (meta.ownerAsn) parts.push(`as${meta.ownerAsn}`);
	const cat = communityCategoryLabel(meta.category);
	if (cat) parts.push(cat);
	for (const f of meta.fields ?? []) {
		if (f.name) parts.push(f.name);
		if (f.rawValue) parts.push(f.rawValue);
		if (f.description) parts.push(f.description);
	}
	return parts.join(' ').toLowerCase();
}

/** Multiset diff preserving community order and duplicate counts. */
export function diffCommunities(
	oldComms: string[],
	newComms: string[]
): { unchanged: string[]; removed: string[]; added: string[] } {
	const newCounts = new Map<string, number>();
	for (const c of newComms) {
		newCounts.set(c, (newCounts.get(c) ?? 0) + 1);
	}

	const keptCounts = new Map<string, number>();
	const unchanged: string[] = [];
	const removed: string[] = [];

	for (const c of oldComms) {
		const avail = newCounts.get(c) ?? 0;
		if (avail > 0) {
			newCounts.set(c, avail - 1);
			keptCounts.set(c, (keptCounts.get(c) ?? 0) + 1);
			unchanged.push(c);
		} else {
			removed.push(c);
		}
	}

	const added: string[] = [];
	for (const c of newComms) {
		const kept = keptCounts.get(c) ?? 0;
		if (kept > 0) {
			keptCounts.set(c, kept - 1);
		} else {
			added.push(c);
		}
	}

	return { unchanged, removed, added };
}

/** Resets community store state; for unit tests. */
export function _resetCommunitiesStore() {
	communityDisplayMode.set('decoded');
	communityCatalog.set([]);
	catalogLoaded = false;
	catalogInflight = null;
}
