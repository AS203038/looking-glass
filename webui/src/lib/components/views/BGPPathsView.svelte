<script lang="ts">
	import type { Pb } from '$lib/grpc';
	import { formatBgpAge } from '$lib/bgp';
	import { computeVirtualWindow } from '$lib/virtual';
	import { formatPeerRoutesParam, pivotQuery } from '$lib/stores/query';
	import { communityDisplayMode, communitySearchText } from '$lib/stores/communities';
	import CommunityChip from '$lib/components/CommunityChip.svelte';
	import Search from '@lucide/svelte/icons/search';

	interface Props {
		paths: Pb.BGPPaths;
		routerId?: string;
		nextPageToken?: string;
		loadingMore?: boolean;
		onLoadMore?: () => void;
	}
	let { paths, routerId, nextPageToken = '', loadingMore = false, onLoadMore }: Props = $props();

	type SortKey = 'prefix' | 'med' | 'localPref' | 'ageSeconds';
	let searchQuery = $state('');
	let bestOnly = $state(false);
	let sortKey = $state<SortKey | null>(null);
	let sortAsc = $state(true);

	function toggleSort(key: SortKey) {
		if (sortKey === key) {
			if (sortAsc) {
				sortAsc = false;
			} else {
				sortKey = null;
				sortAsc = true;
			}
		} else {
			sortKey = key;
			sortAsc = true;
		}
	}

	function ariaSortFor(key: SortKey): 'ascending' | 'descending' | 'none' {
		if (sortKey !== key) return 'none';
		return sortAsc ? 'ascending' : 'descending';
	}

	const rawRows = $derived(paths.paths ?? []);
	const commMeta = $derived(paths.communityMetadata ?? {});
	const hasBest = $derived.by(() => {
		const n = Math.min(rawRows.length, 500);
		for (let i = 0; i < n; i++) {
			if (rawRows[i].best) return true;
		}
		return false;
	});
	const hasOrigin = $derived.by(() => {
		const n = Math.min(rawRows.length, 500);
		for (let i = 0; i < n; i++) {
			if (rawRows[i].origin) return true;
		}
		return false;
	});
	const hasAge = $derived.by(() => {
		const n = Math.min(rawRows.length, 500);
		for (let i = 0; i < n; i++) {
			if (rawRows[i].ageSeconds > 0n) return true;
		}
		return false;
	});

	const filteredRows = $derived.by(() => {
		const q = searchQuery.trim().toLowerCase();
		if (!q && !bestOnly) return rawRows;
		return rawRows.filter((p) => {
			if (bestOnly && !p.best) return false;
			if (!q) return true;
			if (p.prefix?.toLowerCase().includes(q)) return true;
			if (p.nexthop?.toLowerCase().includes(q)) return true;
			if (p.peerIp?.toLowerCase().includes(q)) return true;
			if (p.peerAsn && String(p.peerAsn).includes(q)) return true;
			if ((p.asPath ?? []).some((asn) => String(asn).includes(q))) return true;
			if ((p.communities ?? []).some((c) => communitySearchText(c, commMeta[c]).includes(q))) {
				return true;
			}
			if ((p.largeCommunities ?? []).some((c) => communitySearchText(c, commMeta[c]).includes(q))) {
				return true;
			}
			return false;
		});
	});

	const rows = $derived.by(() => {
		if (!sortKey) return filteredRows;
		const key = sortKey;
		const dir = sortAsc ? 1 : -1;
		return [...filteredRows].sort((a, b) => {
			switch (key) {
				case 'prefix':
					return a.prefix.localeCompare(b.prefix) * dir;
				case 'med':
					return (a.med - b.med) * dir;
				case 'localPref':
					return (a.localPref - b.localPref) * dir;
				case 'ageSeconds':
					return (Number(a.ageSeconds) - Number(b.ageSeconds)) * dir;
			}
		});
	});

	const total = $derived(rows.length);
	const ROW_PX = 28;
	let viewPx = $state(384);
	let scrollEl: HTMLDivElement | undefined = $state();
	let scrollTop = $state(0);

	function onScroll() {
		if (scrollEl) scrollTop = scrollEl.scrollTop;
	}

	$effect(() => {
		void searchQuery;
		void bestOnly;
		void sortKey;
		void sortAsc;
		if (scrollEl) {
			scrollEl.scrollTop = 0;
		}
		scrollTop = 0;
	});

	const win = $derived(computeVirtualWindow(total, scrollTop, viewPx, { rowPx: ROW_PX }));
	const visible = $derived(win.virtualized ? rows.slice(win.startIdx, win.endIdx) : rows);

	const colSpan = $derived(7 + (hasOrigin ? 1 : 0) + (hasAge ? 1 : 0));

	function shortOrigin(origin: string): string {
		switch (origin.toLowerCase()) {
			case 'igp':
				return 'i';
			case 'egp':
				return 'e';
			case 'incomplete':
				return '?';
			default:
				return origin || '—';
		}
	}
</script>

<div
	class="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2 font-mono text-xs"
	style="border-color: var(--color-border); color: var(--color-fg-muted);"
>
	<span>
		{#if searchQuery || bestOnly}
			{rows.length} of {rawRows.length} paths
		{:else}
			{rawRows.length} path{rawRows.length === 1 ? '' : 's'}
		{/if}
	</span>
	<div class="flex flex-wrap items-center gap-2">
		{#if hasBest}
			<button
				type="button"
				class="rounded-md border px-2 py-0.5 text-[11px] transition-colors"
				class:font-semibold={bestOnly}
				style="border-color: {bestOnly
					? 'var(--color-success)'
					: 'var(--color-border)'}; background-color: {bestOnly
					? 'color-mix(in oklab, var(--color-success) 16%, transparent)'
					: 'transparent'}; color: {bestOnly ? 'var(--color-success)' : 'var(--color-fg-muted)'};"
				aria-pressed={bestOnly}
				onclick={() => (bestOnly = !bestOnly)}
			>
				Best only
			</button>
		{/if}
		<div
			class="inline-flex overflow-hidden rounded-md border"
			style="border-color: var(--color-border);"
			role="group"
			aria-label="Community display mode"
		>
			<button
				type="button"
				class="px-2 py-0.5 text-[11px]"
				class:font-semibold={$communityDisplayMode === 'decoded'}
				style:background-color={$communityDisplayMode === 'decoded'
					? 'var(--color-bg-inset)'
					: 'transparent'}
				onclick={() => communityDisplayMode.set('decoded')}
				title="Show decoded community labels"
			>
				Labels
			</button>
			<button
				type="button"
				class="px-2 py-0.5 text-[11px]"
				class:font-semibold={$communityDisplayMode === 'raw'}
				style:background-color={$communityDisplayMode === 'raw'
					? 'var(--color-bg-inset)'
					: 'transparent'}
				onclick={() => communityDisplayMode.set('raw')}
				title="Show numeric ASN:VALUE communities"
			>
				Numeric
			</button>
		</div>
		<div class="relative">
			<Search
				size={13}
				class="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 opacity-60"
			/>
			<input
				type="search"
				placeholder="Filter prefix, ASN, community…"
				aria-label="Filter BGP paths"
				bind:value={searchQuery}
				class="lg-input w-56 !py-1 !pl-8 font-mono text-xs"
			/>
		</div>
	</div>
</div>

<div
	bind:this={scrollEl}
	bind:clientHeight={viewPx}
	onscroll={onScroll}
	class="flex-1 overflow-auto"
>
	<table class="w-full font-mono text-xs tabular-nums">
		<thead
			class="sticky top-0 z-10"
			style="background-color: var(--color-bg-inset); color: var(--color-fg-subtle);"
		>
			<tr class="text-left">
				<th
					class="px-3 py-2 font-normal tracking-wider uppercase"
					aria-sort={ariaSortFor('prefix')}
				>
					<button type="button" class="hover:underline" onclick={() => toggleSort('prefix')}>
						Prefix{sortKey === 'prefix' ? (sortAsc ? ' ↑' : ' ↓') : ''}
					</button>
				</th>
				<th class="px-3 py-2 font-normal tracking-wider uppercase">Next-hop</th>
				<th
					class="px-3 py-2 text-right font-normal tracking-wider uppercase"
					title="Multi-Exit Discriminator (MED)"
					aria-sort={ariaSortFor('med')}
				>
					<button type="button" class="hover:underline" onclick={() => toggleSort('med')}>
						MED{sortKey === 'med' ? (sortAsc ? ' ↑' : ' ↓') : ''}
					</button>
				</th>
				<th
					class="px-3 py-2 text-right font-normal tracking-wider uppercase"
					title="LOCAL_PREF"
					aria-sort={ariaSortFor('localPref')}
				>
					<button type="button" class="hover:underline" onclick={() => toggleSort('localPref')}>
						LocPref{sortKey === 'localPref' ? (sortAsc ? ' ↑' : ' ↓') : ''}
					</button>
				</th>
				{#if hasOrigin}
					<th class="px-3 py-2 font-normal tracking-wider uppercase" title="BGP Origin">Org</th>
				{/if}
				<th class="px-3 py-2 font-normal tracking-wider uppercase">AS-path</th>
				<th class="px-3 py-2 font-normal tracking-wider uppercase">Peer</th>
				{#if hasAge}
					<th
						class="px-3 py-2 text-right font-normal tracking-wider uppercase"
						aria-sort={ariaSortFor('ageSeconds')}
					>
						<button type="button" class="hover:underline" onclick={() => toggleSort('ageSeconds')}>
							Age{sortKey === 'ageSeconds' ? (sortAsc ? ' ↑' : ' ↓') : ''}
						</button>
					</th>
				{/if}
				<th class="px-3 py-2 font-normal tracking-wider uppercase">Communities</th>
			</tr>
		</thead>
		<tbody>
			{#if win.padTopPx > 0}
				<tr aria-hidden="true" style="height: {win.padTopPx}px;"><td colspan={colSpan}></td></tr>
			{/if}
			{#if rows.length === 0 && rawRows.length > 0}
				<tr class="border-t" style="border-color: var(--color-border);">
					<td colspan={colSpan} class="px-4 py-6 text-center" style="color: var(--color-fg-muted);">
						<span>No paths match the active filter.</span>
						<button
							type="button"
							class="lg-btn lg-btn-outline ml-2 h-7 !px-2 text-xs"
							onclick={() => {
								searchQuery = '';
								bestOnly = false;
							}}
						>
							Clear filters
						</button>
					</td>
				</tr>
			{/if}
			{#each visible as p, i (win.startIdx + i)}
				<tr
					class="lg-table-row border-t align-top"
					style="border-color: var(--color-border);{win.virtualized
						? ` height: ${ROW_PX}px;`
						: ''}{p.best
						? ' background-color: color-mix(in oklab, var(--color-success) 6%, transparent);'
						: ''}"
				>
					<td class="px-3 py-1 whitespace-nowrap">
						{#if p.best}
							<span class="mr-1" style="color: var(--color-success);" title="best">▸</span>
						{/if}
						<button
							type="button"
							class="lg-pivot"
							title={`Pivot: bgp_route ${p.prefix} (Shift+Click to run)`}
							onclick={(e) =>
								pivotQuery({
									command: 'bgp_route',
									parameter: p.prefix,
									execute: e.shiftKey
								})}
						>
							{p.prefix}
						</button>
					</td>
					<td class="px-3 py-1 whitespace-nowrap">
						{#if p.nexthop}
							<button
								type="button"
								class="lg-pivot"
								title={`Pivot: ping ${p.nexthop} (Shift+Click to run)`}
								onclick={(e) =>
									pivotQuery({ command: 'ping', parameter: p.nexthop, execute: e.shiftKey })}
							>
								{p.nexthop}
							</button>
						{:else}
							—
						{/if}
					</td>
					<td
						class="px-3 py-1 text-right whitespace-nowrap tabular-nums"
						style="color: var(--color-fg-muted);"
					>
						{p.med ? p.med : '—'}
					</td>
					<td
						class="px-3 py-1 text-right whitespace-nowrap tabular-nums"
						style="color: var(--color-fg-muted);"
					>
						{p.localPref ? p.localPref : '—'}
					</td>
					{#if hasOrigin}
						<td class="px-3 py-1 whitespace-nowrap" title={p.origin}>
							{shortOrigin(p.origin)}
						</td>
					{/if}
					<td class="px-3 py-1 whitespace-nowrap" style="color: var(--color-fg-muted);">
						{#if (p.asPath ?? []).length > 0}
							{#each p.asPath ?? [] as asn, ai (ai)}
								{#if ai > 0}<span> </span>{/if}<button
									type="button"
									class="lg-pivot"
									title={`Pivot: bgp_aspath_regex _${asn}_ (Shift+Click to run)`}
									onclick={(e) =>
										pivotQuery({
											command: 'bgp_aspath_regex',
											parameter: `_${asn}_`,
											execute: e.shiftKey
										})}
								>
									{asn}
								</button>
							{/each}
						{:else}
							—
						{/if}
					</td>
					<td class="px-3 py-1 whitespace-nowrap" style="color: var(--color-fg-muted);">
						{#if p.peerAsn}AS{p.peerAsn}{/if}
						{#if p.peerIp}
							<button
								type="button"
								class="lg-pivot ml-1"
								title={`Pivot: bgp_peer_routes ${p.peerIp} (Shift+Click to run)`}
								onclick={(e) =>
									pivotQuery({
										command: 'bgp_peer_routes',
										parameter: formatPeerRoutesParam(p.peerIp, 'received', ''),
										selectRouterId: routerId,
										execute: e.shiftKey
									})}
							>
								{p.peerIp}
							</button>
						{/if}
						{#if !p.peerAsn && !p.peerIp}—{/if}
					</td>
					{#if hasAge}
						<td
							class="px-3 py-1 text-right whitespace-nowrap"
							style="color: var(--color-fg-muted);"
						>
							{formatBgpAge(p.ageSeconds)}
						</td>
					{/if}
					<td class={win.virtualized ? 'truncate px-3 py-1 whitespace-nowrap' : 'px-3 py-1'}>
						{#if (p.communities ?? []).length === 0 && (p.largeCommunities ?? []).length === 0}
							<span style="color: var(--color-fg-subtle);">—</span>
						{:else if win.virtualized}
							<span class="inline-block max-w-full truncate align-bottom">
								{#each p.communities ?? [] as c, ci (ci)}{#if ci > 0}<span>
										</span>{/if}<CommunityChip
										raw={c}
										meta={commMeta[c]}
										mode={$communityDisplayMode}
									/>{/each}{#each p.largeCommunities ?? [] as c, ci (ci)}{#if ci > 0 || (p.communities ?? []).length > 0}<span>
										</span>{/if}<CommunityChip
										raw={c}
										isLarge={true}
										meta={commMeta[c]}
										mode={$communityDisplayMode}
									/>{/each}
							</span>
						{:else}
							<span class="inline-flex flex-wrap gap-1">
								{#each p.communities ?? [] as c, ci (ci)}
									<CommunityChip raw={c} meta={commMeta[c]} mode={$communityDisplayMode} />
								{/each}
								{#each p.largeCommunities ?? [] as c, ci (ci)}
									<CommunityChip
										raw={c}
										isLarge={true}
										meta={commMeta[c]}
										mode={$communityDisplayMode}
									/>
								{/each}
							</span>
						{/if}
					</td>
				</tr>
			{/each}
			{#if win.padBotPx > 0}
				<tr aria-hidden="true" style="height: {win.padBotPx}px;"><td colspan={colSpan}></td></tr>
			{/if}
		</tbody>
	</table>
</div>
{#if win.virtualized || (nextPageToken && onLoadMore)}
	<div
		class="flex items-center justify-between gap-2 border-t px-4 py-2 font-mono text-xs"
		style="border-color: var(--color-border); color: var(--color-fg-muted);"
	>
		<span>
			{#if win.virtualized}
				<span style="color: var(--color-fg-subtle);">
					Virtualized ({rows.length.toLocaleString()} paths) — scroll to inspect rows
				</span>
			{:else}
				<span>{rows.length} paths loaded</span>
			{/if}
		</span>
		{#if nextPageToken && onLoadMore}
			<button
				type="button"
				class="lg-btn lg-btn-outline h-7 !px-2.5 text-xs"
				disabled={loadingMore}
				onclick={onLoadMore}
			>
				{loadingMore ? 'Loading…' : 'Load more routes'}
			</button>
		{/if}
	</div>
{/if}
