<script lang="ts">
	import type { Pb } from '$lib/grpc';
	import { bgpStateBadgeClass, formatBgpAge } from '$lib/bgp';
	import { formatPeerRoutesParam, pivotQuery } from '$lib/stores/query';
	import Search from '@lucide/svelte/icons/search';

	interface Props {
		summary: Pb.BGPSummaryParsed;
		routerId?: string;
	}
	let { summary, routerId }: Props = $props();

	type SortKey =
		'peerIp' | 'peerAsn' | 'state' | 'uptimeSeconds' | 'prefixesReceived' | 'prefixesSent';
	type StateFilter = 'all' | 'established' | 'down';
	let searchQuery = $state('');
	let stateFilter = $state<StateFilter>('all');
	let sortKey = $state<SortKey | null>(null);
	let sortAsc = $state(true);

	function isPeerEstablished(state: string): boolean {
		const base = state.split('(')[0].trim().toLowerCase();
		return base === 'established';
	}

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

	const allPeers = $derived(summary.peers ?? []);
	const establishedCount = $derived(allPeers.filter((p) => isPeerEstablished(p.state)).length);
	const downCount = $derived(allPeers.length - establishedCount);

	const filteredRows = $derived(
		allPeers.filter((p) => {
			if (stateFilter === 'established' && !isPeerEstablished(p.state)) return false;
			if (stateFilter === 'down' && isPeerEstablished(p.state)) return false;
			if (!searchQuery) return true;
			const q = searchQuery.toLowerCase();
			return (
				p.peerIp?.toLowerCase().includes(q) ||
				p.peerAsn?.toString().includes(q) ||
				p.description?.toLowerCase().includes(q) ||
				p.state?.toLowerCase().includes(q)
			);
		})
	);

	const rows = $derived.by(() => {
		if (!sortKey) return filteredRows;
		const key = sortKey;
		const dir = sortAsc ? 1 : -1;
		return [...filteredRows].sort((a, b) => {
			switch (key) {
				case 'peerAsn':
					return (a.peerAsn - b.peerAsn) * dir;
				case 'uptimeSeconds':
					return (Number(a.uptimeSeconds) - Number(b.uptimeSeconds)) * dir;
				case 'prefixesReceived':
					return (Number(a.prefixesReceived) - Number(b.prefixesReceived)) * dir;
				case 'prefixesSent':
					return (Number(a.prefixesSent) - Number(b.prefixesSent)) * dir;
				case 'state':
					return a.state.localeCompare(b.state) * dir;
				case 'peerIp':
					return a.peerIp.localeCompare(b.peerIp) * dir;
			}
		});
	});

	const hasDescriptions = $derived((summary.peers ?? []).some((p) => !!p.description));
	const hasAccepted = $derived((summary.peers ?? []).some((p) => p.prefixesAccepted > 0n));
	const colSpan = $derived(7 + (hasDescriptions ? 1 : 0) + (hasAccepted ? 1 : 0));

	function pivotPeer(peerIp: string, execute = false) {
		if (!peerIp) return;
		pivotQuery({
			command: 'bgp_peer_routes',
			parameter: formatPeerRoutesParam(peerIp, 'received', ''),
			selectRouterId: routerId,
			execute
		});
	}
</script>

<div
	class="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2 font-mono text-xs"
	style="border-color: var(--color-border); color: var(--color-fg-muted);"
>
	<div class="flex items-center gap-3">
		{#if summary.localAsn}
			<span>local AS <span style="color: var(--color-fg);">{summary.localAsn}</span></span>
		{/if}
		{#if summary.routerId}
			<span>router-id <span style="color: var(--color-fg);">{summary.routerId}</span></span>
		{/if}
	</div>
	<div class="ml-auto flex flex-wrap items-center gap-2">
		{#if allPeers.length > 0}
			<div
				class="inline-flex overflow-hidden rounded-md border"
				style="border-color: var(--color-border);"
				role="group"
				aria-label="Filter peers by state"
			>
				<button
					type="button"
					class="px-2 py-0.5 text-[11px]"
					class:font-semibold={stateFilter === 'all'}
					style:background-color={stateFilter === 'all' ? 'var(--color-bg-inset)' : 'transparent'}
					onclick={() => (stateFilter = 'all')}
				>
					All ({allPeers.length})
				</button>
				<button
					type="button"
					class="px-2 py-0.5 text-[11px]"
					class:font-semibold={stateFilter === 'established'}
					style:background-color={stateFilter === 'established'
						? 'var(--color-bg-inset)'
						: 'transparent'}
					onclick={() => (stateFilter = 'established')}
				>
					Established ({establishedCount})
				</button>
				<button
					type="button"
					class="px-2 py-0.5 text-[11px]"
					class:font-semibold={stateFilter === 'down'}
					style:background-color={stateFilter === 'down' ? 'var(--color-bg-inset)' : 'transparent'}
					onclick={() => (stateFilter = 'down')}
				>
					Down ({downCount})
				</button>
			</div>
		{/if}
		<div class="relative">
			<Search
				size={13}
				class="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 opacity-60"
			/>
			<input
				type="search"
				placeholder="Search ASN, IP, Desc…"
				aria-label="Filter BGP peers"
				bind:value={searchQuery}
				class="lg-input w-52 !py-1 !pl-8 font-mono text-xs"
			/>
		</div>
	</div>
</div>

<div class="flex-1 overflow-auto">
	<table class="w-full font-mono text-xs tabular-nums">
		<thead
			class="sticky top-0"
			style="background-color: var(--color-bg-inset); color: var(--color-fg-subtle);"
		>
			<tr class="text-left">
				{#if hasDescriptions}
					<th class="px-3 py-2 font-normal tracking-wider uppercase">Description</th>
				{/if}
				<th
					class="px-3 py-2 font-normal tracking-wider uppercase"
					aria-sort={ariaSortFor('peerIp')}
				>
					<button type="button" class="hover:underline" onclick={() => toggleSort('peerIp')}>
						Peer{sortKey === 'peerIp' ? (sortAsc ? ' ↑' : ' ↓') : ''}
					</button>
				</th>
				<th
					class="px-3 py-2 font-normal tracking-wider uppercase"
					aria-sort={ariaSortFor('peerAsn')}
				>
					<button type="button" class="hover:underline" onclick={() => toggleSort('peerAsn')}>
						AS{sortKey === 'peerAsn' ? (sortAsc ? ' ↑' : ' ↓') : ''}
					</button>
				</th>
				<th class="px-3 py-2 font-normal tracking-wider uppercase">AF</th>
				<th class="px-3 py-2 font-normal tracking-wider uppercase" aria-sort={ariaSortFor('state')}>
					<button type="button" class="hover:underline" onclick={() => toggleSort('state')}>
						State{sortKey === 'state' ? (sortAsc ? ' ↑' : ' ↓') : ''}
					</button>
				</th>
				<th
					class="px-3 py-2 font-normal tracking-wider uppercase"
					aria-sort={ariaSortFor('uptimeSeconds')}
				>
					<button type="button" class="hover:underline" onclick={() => toggleSort('uptimeSeconds')}>
						Uptime{sortKey === 'uptimeSeconds' ? (sortAsc ? ' ↑' : ' ↓') : ''}
					</button>
				</th>
				<th
					class="px-3 py-2 text-right font-normal tracking-wider uppercase"
					aria-sort={ariaSortFor('prefixesReceived')}
				>
					<button
						type="button"
						class="hover:underline"
						onclick={() => toggleSort('prefixesReceived')}
					>
						Pfx&nbsp;in{sortKey === 'prefixesReceived' ? (sortAsc ? ' ↑' : ' ↓') : ''}
					</button>
				</th>
				{#if hasAccepted}
					<th class="px-3 py-2 text-right font-normal tracking-wider uppercase">Pfx&nbsp;acc</th>
				{/if}
				<th
					class="px-3 py-2 text-right font-normal tracking-wider uppercase"
					aria-sort={ariaSortFor('prefixesSent')}
				>
					<button type="button" class="hover:underline" onclick={() => toggleSort('prefixesSent')}>
						Pfx&nbsp;out{sortKey === 'prefixesSent' ? (sortAsc ? ' ↑' : ' ↓') : ''}
					</button>
				</th>
			</tr>
		</thead>
		<tbody>
			{#if rows.length === 0 && allPeers.length > 0}
				<tr class="border-t" style="border-color: var(--color-border);">
					<td colspan={colSpan} class="px-4 py-6 text-center" style="color: var(--color-fg-muted);">
						<span>No peers match the active filter.</span>
						<button
							type="button"
							class="lg-btn lg-btn-outline ml-2 h-7 !px-2 text-xs"
							onclick={() => {
								searchQuery = '';
								stateFilter = 'all';
							}}
						>
							Clear filters
						</button>
					</td>
				</tr>
			{/if}
			{#each rows as p, i (i)}
				<tr class="lg-table-row border-t" style="border-color: var(--color-border);">
					{#if hasDescriptions}
						<td class="px-3 py-1.5 whitespace-nowrap" style="color: var(--color-fg-subtle);">
							{p.description || '—'}
						</td>
					{/if}
					<td class="px-3 py-1.5 whitespace-nowrap">
						<button
							type="button"
							class="lg-pivot"
							title={`Pivot: inspect routes for ${p.peerIp} (Shift+Click to run)`}
							onclick={(e) => pivotPeer(p.peerIp, e.shiftKey)}
						>
							{p.peerIp}
						</button>
					</td>
					<td class="px-3 py-1.5">
						<button
							type="button"
							class="lg-pivot"
							title={`Pivot: bgp_aspath_regex _${p.peerAsn}_ (Shift+Click to run)`}
							onclick={(e) =>
								pivotQuery({
									command: 'bgp_aspath_regex',
									parameter: `_${p.peerAsn}_`,
									execute: e.shiftKey
								})}
						>
							{p.peerAsn}
						</button>
					</td>
					<td class="px-3 py-1.5" style="color: var(--color-fg-muted);">
						{p.addressFamily?.replace('-unicast', '') ?? '—'}
					</td>
					<td class="px-3 py-1.5">
						<span class="lg-badge {bgpStateBadgeClass(p.state)} !px-1.5 !py-0 text-[10px]">
							{p.state}
						</span>
						{#if p.stateDetail}
							<span class="ml-1" style="color: var(--color-fg-subtle);">{p.stateDetail}</span>
						{/if}
					</td>
					<td class="px-3 py-1.5" style="color: var(--color-fg-muted);">
						{formatBgpAge(p.uptimeSeconds)}
					</td>
					<td class="px-3 py-1.5 text-right">{Number(p.prefixesReceived).toLocaleString()}</td>
					{#if hasAccepted}
						<td class="px-3 py-1.5 text-right">{Number(p.prefixesAccepted).toLocaleString()}</td>
					{/if}
					<td class="px-3 py-1.5 text-right">{Number(p.prefixesSent).toLocaleString()}</td>
				</tr>
			{/each}
		</tbody>
	</table>
</div>
<div
	class="border-t px-4 py-2 font-mono text-xs"
	style="border-color: var(--color-border); color: var(--color-fg-muted);"
>
	{#if searchQuery || stateFilter !== 'all'}
		Showing {rows.length} of {allPeers.length} peers (filtered)
	{:else}
		{rows.length} peer{rows.length === 1 ? '' : 's'}
	{/if}
</div>
