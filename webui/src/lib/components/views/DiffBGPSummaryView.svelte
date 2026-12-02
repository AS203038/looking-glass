<script lang="ts">
	import type { Pb } from '$lib/grpc';
	import { bgpStateBadgeClass } from '$lib/bgp';

	interface Props {
		oldSummary: Pb.BGPSummaryParsed;
		newSummary: Pb.BGPSummaryParsed;
	}
	let { oldSummary, newSummary }: Props = $props();

	interface DiffPeer {
		key: string;
		ip: string;
		family: string;
		old?: Pb.BGPPeer;
		new?: Pb.BGPPeer;
		status: 'added' | 'removed' | 'changed' | 'unchanged';
	}

	const rows = $derived.by(() => {
		const keyOf = (p: Pb.BGPPeer) => `${p.peerIp}|${p.addressFamily}`;
		const differ = (a: Pb.BGPPeer, b: Pb.BGPPeer) =>
			a.state !== b.state || a.prefixesReceived !== b.prefixesReceived;
		const map = new Map<string, DiffPeer>();
		for (const p of oldSummary.peers || []) {
			const key = keyOf(p);
			map.set(key, { key, ip: p.peerIp, family: p.addressFamily, old: p, status: 'removed' });
		}
		for (const p of newSummary.peers || []) {
			const key = keyOf(p);
			if (map.has(key)) {
				const existing = map.get(key)!;
				existing.new = p;
				existing.status = differ(existing.old!, p) ? 'changed' : 'unchanged';
			} else {
				map.set(key, { key, ip: p.peerIp, family: p.addressFamily, new: p, status: 'added' });
			}
		}
		const all = Array.from(map.values());
		const paired = new Set<DiffPeer>();
		for (const lone of all.filter(
			(r) => !r.family && (r.status === 'added' || r.status === 'removed')
		)) {
			const other = lone.status === 'added' ? 'removed' : 'added';
			for (const r of all.filter((r) => r.ip === lone.ip && r.family && r.status === other)) {
				if (lone.new) r.new = lone.new;
				else r.old = lone.old;
				r.status = differ(r.old!, r.new!) ? 'changed' : 'unchanged';
				paired.add(lone);
			}
		}
		return all.filter((r) => !paired.has(r)).sort((a, b) => a.ip.localeCompare(b.ip));
	});

	let changesOnly = $state(false);

	const diffCounts = $derived.by(() => {
		let added = 0;
		let removed = 0;
		let changed = 0;
		for (const r of rows) {
			if (r.status === 'added') added++;
			else if (r.status === 'removed') removed++;
			else if (r.status === 'changed') changed++;
		}
		return { added, removed, changed };
	});

	const visibleRows = $derived(changesOnly ? rows.filter((r) => r.status !== 'unchanged') : rows);
</script>

<div
	class="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-1.5 font-mono text-xs"
	style="border-color: var(--color-border); color: var(--color-fg-muted);"
>
	<div class="flex flex-wrap items-center gap-2">
		<span>{visibleRows.length} peer{visibleRows.length === 1 ? '' : 's'}</span>
		{#if diffCounts.added > 0}
			<span class="lg-badge lg-badge-success !px-1.5 !py-0 text-[10px]">+{diffCounts.added}</span>
		{/if}
		{#if diffCounts.removed > 0}
			<span class="lg-badge lg-badge-danger !px-1.5 !py-0 text-[10px]">-{diffCounts.removed}</span>
		{/if}
		{#if diffCounts.changed > 0}
			<span class="lg-badge lg-badge-warning !px-1.5 !py-0 text-[10px]">~{diffCounts.changed}</span>
		{/if}
	</div>
	<button
		type="button"
		class="rounded-md border px-2 py-0.5 text-[11px] transition-colors"
		class:font-semibold={changesOnly}
		style="border-color: {changesOnly
			? 'var(--color-accent)'
			: 'var(--color-border)'}; background-color: {changesOnly
			? 'color-mix(in oklab, var(--color-accent) 16%, transparent)'
			: 'transparent'}; color: {changesOnly ? 'var(--color-accent)' : 'var(--color-fg-muted)'};"
		aria-pressed={changesOnly}
		onclick={() => (changesOnly = !changesOnly)}
	>
		Changes only
	</button>
</div>

<div class="flex-1 overflow-auto bg-(--color-bg)">
	<table class="w-full font-mono text-xs tabular-nums">
		<thead
			class="sticky top-0"
			style="background-color: var(--color-bg-inset); color: var(--color-fg-subtle);"
		>
			<tr class="text-left">
				<th class="px-3 py-2 font-normal">Diff</th>
				<th class="px-3 py-2 font-normal">Peer</th>
				<th class="px-3 py-2 font-normal">State</th>
				<th class="px-3 py-2 text-right font-normal">Pfx&nbsp;in</th>
			</tr>
		</thead>
		<tbody>
			{#if visibleRows.length === 0}
				<tr class="border-t" style="border-color: var(--color-border);">
					<td colspan="4" class="px-4 py-6 text-center" style="color: var(--color-fg-muted);">
						No differences found.
					</td>
				</tr>
			{/if}
			{#each visibleRows as r (r.key)}
				<tr
					class="border-t"
					style="border-color: var(--color-border); background-color: {r.status === 'added'
						? 'color-mix(in oklab, var(--color-success) 10%, transparent)'
						: r.status === 'removed'
							? 'color-mix(in oklab, var(--color-danger) 10%, transparent)'
							: r.status === 'changed'
								? 'color-mix(in oklab, var(--color-warning) 10%, transparent)'
								: 'transparent'};"
				>
					<td class="px-3 py-1.5 font-bold whitespace-nowrap">
						{#if r.status === 'added'}<span style="color: var(--color-success)">+</span>
						{:else if r.status === 'removed'}<span style="color: var(--color-danger)">-</span>
						{:else if r.status === 'changed'}<span style="color: var(--color-warning)">~</span>
						{/if}
					</td>
					<td class="px-3 py-1.5 whitespace-nowrap">
						{r.ip}
						{#if r.family}<span style="color: var(--color-fg-subtle);">{r.family}</span>{/if}
						<span style="color: var(--color-fg-subtle);">AS{r.new?.peerAsn || r.old?.peerAsn}</span>
					</td>
					<td class="px-3 py-1.5">
						{#if r.status === 'changed' && r.old?.state !== r.new?.state}
							<span class="mr-1 line-through opacity-50">{r.old?.state}</span>
							<span class="lg-badge {bgpStateBadgeClass(r.new!.state)} !px-1.5 !py-0 text-[10px]">
								{r.new!.state}
							</span>
						{:else}
							<span
								class="lg-badge {bgpStateBadgeClass(
									(r.new || r.old)!.state
								)} !px-1.5 !py-0 text-[10px]"
							>
								{(r.new || r.old)!.state}
							</span>
						{/if}
					</td>
					<td class="px-3 py-1.5 text-right">
						{#if r.status === 'changed' && r.old?.prefixesReceived !== r.new?.prefixesReceived}
							<span class="mr-1 line-through opacity-50">{Number(r.old?.prefixesReceived)}</span>
							<span class="font-bold text-(--color-success)">
								{Number(r.new?.prefixesReceived)}
							</span>
						{:else}
							{Number((r.new || r.old)?.prefixesReceived)}
						{/if}
					</td>
				</tr>
			{/each}
		</tbody>
	</table>
</div>
