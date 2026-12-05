import { beforeEach, describe, expect, it, vi } from 'vitest';
import { get } from 'svelte/store';
import { fromJson } from '@bufbuild/protobuf';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import * as grpc from '$lib/grpc';
import {
	_resetCommunitiesStore,
	communityCatalog,
	ensureCommunityCatalog,
	filterCommunityCatalog
} from './communities';

function makeLocalEntry(idx: number): Pb.CommunityDefinitionEntry {
	return fromJson(Pb.CommunityDefinitionEntrySchema, {
		name: `CUSTOM-${idx}`,
		displayLabel: `Custom ${idx}`,
		patternExample: `65000:${idx}`,
		exact: true,
		category: 'COMMUNITY_CATEGORY_INFORMATIONAL',
		description: `Custom community ${idx}`,
		ownerAsn: 65000,
		ownerOrg: 'Custom Org',
		sourceKind: 'COMMUNITY_SOURCE_KIND_LOCAL',
		type: 'COMMUNITY_TYPE_REGULAR'
	});
}

function makeWellKnownEntry(name: string, value: number): Pb.CommunityDefinitionEntry {
	return fromJson(Pb.CommunityDefinitionEntrySchema, {
		name,
		displayLabel: name,
		patternExample: `65535:${value}`,
		exact: true,
		category: 'COMMUNITY_CATEGORY_ACTION',
		description: `${name} well-known community`,
		ownerAsn: 65535,
		ownerOrg: 'IANA',
		sourceKind: 'COMMUNITY_SOURCE_KIND_WELL_KNOWN',
		type: 'COMMUNITY_TYPE_REGULAR'
	});
}

describe('communities store', () => {
	beforeEach(() => {
		vi.restoreAllMocks();
		_resetCommunitiesStore();
	});

	it('merges custom LOCAL and RFC WELL_KNOWN entries without crowding out RFC hints', () => {
		const locals = Array.from({ length: 75 }, (_, i) => makeLocalEntry(i + 1));
		const wellKnown = Array.from({ length: 15 }, (_, i) =>
			makeWellKnownEntry(i === 0 ? 'BLACKHOLE' : `RFC-${i}`, i === 0 ? 666 : i)
		);
		const all = [...locals, ...wellKnown];

		const emptyQuery = filterCommunityCatalog(all, '');
		expect(emptyQuery).toHaveLength(90);
		expect(
			emptyQuery.filter((e) => e.sourceKind === Pb.CommunitySourceKind.WELL_KNOWN)
		).toHaveLength(15);

		expect(filterCommunityCatalog(all, 'rfc')).toHaveLength(15);
		expect(filterCommunityCatalog(all, 'blackhole').map((e) => e.patternExample)).toEqual([
			'65535:666'
		]);
		expect(filterCommunityCatalog(all, '65535')).toHaveLength(15);

		// When custom entries exceed default 200 cap, all 15 WELL_KNOWN entries still survive.
		const manyLocals = Array.from({ length: 250 }, (_, i) => makeLocalEntry(i + 1));
		const capped = filterCommunityCatalog([...manyLocals, ...wellKnown], '');
		expect(capped).toHaveLength(200);
		expect(capped.filter((e) => e.sourceKind === Pb.CommunitySourceKind.LOCAL)).toHaveLength(185);
		expect(capped.filter((e) => e.sourceKind === Pb.CommunitySourceKind.WELL_KNOWN)).toHaveLength(
			15
		);
	});

	it('deduplicates exact LOCAL overrides of WELL_KNOWN entries and preserves UNSPECIFIED', () => {
		const localOverride = fromJson(Pb.CommunityDefinitionEntrySchema, {
			name: 'LOCAL-BLACKHOLE',
			displayLabel: 'LOCAL-BLACKHOLE',
			patternExample: '65535:666',
			exact: true,
			sourceKind: 'COMMUNITY_SOURCE_KIND_LOCAL',
			type: 'COMMUNITY_TYPE_REGULAR'
		});
		const wkBlackhole = makeWellKnownEntry('BLACKHOLE', 666);
		const wkNoExport = makeWellKnownEntry('NO_EXPORT', 65281);
		const unspecified = fromJson(Pb.CommunityDefinitionEntrySchema, {
			name: 'CUSTOM-UNSPEC',
			displayLabel: 'CUSTOM-UNSPEC',
			patternExample: '64512:1',
			exact: true
		});

		const merged = filterCommunityCatalog(
			[localOverride, wkBlackhole, wkNoExport, unspecified],
			''
		);
		expect(merged.map((e) => `${e.name}@${e.patternExample}`)).toEqual([
			'LOCAL-BLACKHOLE@65535:666',
			'NO_EXPORT@65535:65281',
			'CUSTOM-UNSPEC@64512:1'
		]);
	});

	it('ensureCommunityCatalog requests limit 1000', async () => {
		const listCommunityDefinitions = vi.fn().mockResolvedValue(
			fromJson(Pb.ListCommunityDefinitionsResponseSchema, {
				definitions: [
					{
						name: 'BLACKHOLE',
						displayLabel: 'BLACKHOLE',
						patternExample: '65535:666',
						exact: true,
						category: 'COMMUNITY_CATEGORY_ACTION',
						description: 'BLACKHOLE well-known community',
						ownerAsn: 65535,
						ownerOrg: 'IANA',
						sourceKind: 'COMMUNITY_SOURCE_KIND_WELL_KNOWN',
						type: 'COMMUNITY_TYPE_REGULAR'
					}
				]
			})
		);
		vi.spyOn(grpc, 'LookingGlassClient').mockReturnValue({
			listCommunityDefinitions
		} as unknown as ReturnType<typeof grpc.LookingGlassClient>);

		await ensureCommunityCatalog();
		expect(listCommunityDefinitions).toHaveBeenCalledWith({ limit: 1000 });
		expect(get(communityCatalog)).toHaveLength(1);
	});
});
