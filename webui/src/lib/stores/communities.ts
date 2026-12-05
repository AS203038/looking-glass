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
			const res = await LookingGlassClient().listCommunityDefinitions({ limit: 1000 });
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

export type CommunityCatalogGroup = 'local' | 'well_known' | 'other';

/** Classifies a catalog entry into its display group for CommandDock autocomplete. */
export function communityCatalogGroup(entry: Pb.CommunityDefinitionEntry): CommunityCatalogGroup {
	switch (entry.sourceKind) {
		case Pb.CommunitySourceKind.LOCAL:
			return 'local';
		case Pb.CommunitySourceKind.WELL_KNOWN:
			return 'well_known';
		default:
			return 'other';
	}
}

/** Human-readable group header label for a catalog group. */
export function communityCatalogGroupLabel(group: CommunityCatalogGroup): string {
	switch (group) {
		case 'local':
			return 'Custom';
		case 'well_known':
			return 'RFC / IANA Well-Known';
		default:
			return 'Discovered';
	}
}

function matchesCatalogEntry(e: Pb.CommunityDefinitionEntry, q: string): boolean {
	if (e.patternExample?.toLowerCase().includes(q)) return true;
	if (e.name?.toLowerCase().includes(q)) return true;
	if (e.displayLabel?.toLowerCase().includes(q)) return true;
	if (e.description?.toLowerCase().includes(q)) return true;
	if (e.ownerOrg?.toLowerCase().includes(q)) return true;
	if (e.ownerAsn && `as${e.ownerAsn}`.includes(q)) return true;
	const cat = communityCategoryLabel(e.category).toLowerCase();
	if (cat && cat.includes(q)) return true;
	const src = communitySourceLabel(e.sourceKind).toLowerCase();
	if (src && src.includes(q)) return true;
	if (e.sourceKind === Pb.CommunitySourceKind.WELL_KNOWN && 'rfc well-known iana'.includes(q)) {
		return true;
	}
	return false;
}

/**
 * Filters, deduplicates, and merges custom (LOCAL), RFC/IANA (WELL_KNOWN), and
 * discovered entries so custom definitions never crowd out built-in RFC hints.
 */
export function filterCommunityCatalog(
	entries: Pb.CommunityDefinitionEntry[],
	query: string,
	maxItems = 200
): Pb.CommunityDefinitionEntry[] {
	if (maxItems <= 0 || entries.length === 0) return [];
	const q = query.trim().toLowerCase();

	const local: Pb.CommunityDefinitionEntry[] = [];
	const wellKnown: Pb.CommunityDefinitionEntry[] = [];
	const other: Pb.CommunityDefinitionEntry[] = [];

	for (const e of entries) {
		if (q && !matchesCatalogEntry(e, q)) continue;
		const group = communityCatalogGroup(e);
		if (group === 'local') local.push(e);
		else if (group === 'well_known') wellKnown.push(e);
		else other.push(e);
	}

	const seenExact = new Set<string>();
	const dedup = (list: Pb.CommunityDefinitionEntry[]) =>
		list.filter((e) => {
			if (!e.exact || !e.patternExample) return true;
			const key = `${e.type}:${e.patternExample}`;
			if (seenExact.has(key)) return false;
			seenExact.add(key);
			return true;
		});

	const dedupLocal = dedup(local);
	const dedupWellKnown = dedup(wellKnown);
	const dedupOther = dedup(other);

	const wellKnownReserve =
		dedupLocal.length > 0 || dedupOther.length > 0
			? Math.min(dedupWellKnown.length, Math.floor(maxItems / 2))
			: Math.min(dedupWellKnown.length, maxItems);
	const localMax = Math.max(0, maxItems - wellKnownReserve);

	const out: Pb.CommunityDefinitionEntry[] = dedupLocal.slice(0, localMax);
	for (const e of dedupWellKnown) {
		if (out.length >= maxItems) break;
		out.push(e);
	}
	for (const e of dedupOther) {
		if (out.length >= maxItems) break;
		out.push(e);
	}
	return out;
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
