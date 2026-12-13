<script lang="ts">
	import { float32 } from '$lib/format';
	import type { Pb } from '$lib/grpc';
	import {
		annotationTooltip,
		formatMplsDetail,
		formatMplsShort,
		formatMplsWire,
		groupHopBranches
	} from '$lib/traceroute';

	interface Props {
		oldTp: Pb.TracerouteParsed;
		newTp: Pb.TracerouteParsed;
	}
	let { oldTp, newTp }: Props = $props();

	interface DiffHop {
		ttl: number;
		old?: Pb.TracerouteHop;
		new?: Pb.TracerouteHop;
		status: 'added' | 'removed' | 'changed' | 'unchanged';
	}

	function hopDiffKey(hop: Pb.TracerouteHop): string {
		return hop.probes
			.map(
				(p) =>
					`${p.ip}-${p.asn}-${formatMplsWire(p.mplsLabels)}-${p.annotations.join(',')}-${p.mtu}-${p.rttMs}`
			)
			.join('|');
	}

	function resolveProbeDisplay(probes: readonly Pb.TracerouteProbe[]) {
		let lastIp = '';
		let lastHost = '';
		let lastAsn = 0;
		let lastMpls: Pb.MPLSLabel[] = [];
		return probes.map((p) => {
			if (!p.ip && !p.hostname && p.rttMs <= 0) {
				return { isReply: false, label: '*', asn: 0, mpls: [] as Pb.MPLSLabel[], probe: p };
			}
			let ip = p.ip;
			let host = p.hostname;
			let asn = p.asn;
			let mpls = p.mplsLabels;
			if (!ip && !host) {
				ip = lastIp;
				host = lastHost;
				if (asn === 0) asn = lastAsn;
				if (mpls.length === 0) mpls = lastMpls;
			} else {
				lastIp = ip;
				lastHost = host;
				lastAsn = asn;
				lastMpls = mpls;
			}
			const label = host && host !== ip ? host : ip || host || '*';
			return { isReply: true, label, asn, mpls, probe: p };
		});
	}

	const maxTtl = $derived(
		Math.max(
			oldTp.hops.length ? oldTp.hops[oldTp.hops.length - 1].ttl : 0,
			newTp.hops.length ? newTp.hops[newTp.hops.length - 1].ttl : 0
		)
	);

	const rows = $derived.by(() => {
		const oldMap = new Map(oldTp.hops.map((h) => [h.ttl, h]));
		const newMap = new Map(newTp.hops.map((h) => [h.ttl, h]));
		const arr: DiffHop[] = [];

		for (let ttl = 1; ttl <= maxTtl; ttl++) {
			const o = oldMap.get(ttl);
			const n = newMap.get(ttl);
			if (!o && !n) continue;

			if (o && !n) arr.push({ ttl, old: o, status: 'removed' });
			else if (!o && n) arr.push({ ttl, new: n, status: 'added' });
			else if (o && n) {
				arr.push({
					ttl,
					old: o,
					new: n,
					status: hopDiffKey(o) === hopDiffKey(n) ? 'unchanged' : 'changed'
				});
			}
		}
		return arr;
	});

	let changesOnly = $state(false);
	let showTrailingTimeouts = $state(false);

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

	const trailingTimeoutSplit = $derived.by(() => {
		if (changesOnly)
			return { visible: rows.filter((r) => r.status !== 'unchanged'), trailing: [] as DiffHop[] };
		let cut = rows.length;
		while (cut > 0) {
			const item = rows[cut - 1];
			if (
				item.status !== 'unchanged' ||
				!item.new ||
				!groupHopBranches(item.new.probes).allTimedOut
			) {
				break;
			}
			cut--;
		}
		if (rows.length - cut >= 3) {
			return { visible: rows.slice(0, cut), trailing: rows.slice(cut) };
		}
		return { visible: rows, trailing: [] as DiffHop[] };
	});

	const visibleRows = $derived(
		changesOnly || showTrailingTimeouts || trailingTimeoutSplit.trailing.length === 0
			? changesOnly
				? trailingTimeoutSplit.visible
				: rows
			: trailingTimeoutSplit.visible
	);
</script>

<div
	class="flex flex-wrap items-center justify-between gap-2 border-b px-3 py-1.5 font-mono text-xs"
	style="border-color: var(--color-border); color: var(--color-fg-muted);"
>
	<div class="flex flex-wrap items-center gap-1.5">
		<span>{visibleRows.length} hop{visibleRows.length === 1 ? '' : 's'}</span>
		{#if diffCounts.added > 0}
			<span class="lg-badge lg-badge-success lg-badge-sm">+{diffCounts.added}</span>
		{/if}
		{#if diffCounts.removed > 0}
			<span class="lg-badge lg-badge-danger lg-badge-sm">-{diffCounts.removed}</span>
		{/if}
		{#if diffCounts.changed > 0}
			<span class="lg-badge lg-badge-warning lg-badge-sm">~{diffCounts.changed}</span>
		{/if}
	</div>
	<button
		type="button"
		class="lg-chip py-0.5 text-[11px]"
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
				<th class="w-12 px-3 py-2 font-normal tracking-wider uppercase">TTL</th>
				<th class="px-3 py-2 font-normal tracking-wider uppercase">Diff</th>
				<th class="px-3 py-2 font-normal tracking-wider uppercase">Host (Old)</th>
				<th class="px-3 py-2 font-normal tracking-wider uppercase">Host (New)</th>
				<th class="px-3 py-2 text-right font-normal tracking-wider uppercase">RTT</th>
			</tr>
		</thead>
		<tbody>
			{#if visibleRows.length === 0}
				<tr class="border-t" style="border-color: var(--color-border);">
					<td colspan="5" class="px-4 py-6 text-center" style="color: var(--color-fg-muted);">
						No differences found.
					</td>
				</tr>
			{/if}
			{#each visibleRows as r (r.ttl)}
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
					<td
						class="px-3 py-1.5 text-right whitespace-nowrap"
						style="color: var(--color-fg-muted);"
					>
						{r.ttl}
					</td>
					<td class="px-3 py-1.5 font-bold whitespace-nowrap">
						{#if r.status === 'added'}<span style="color: var(--color-success)">+</span>
						{:else if r.status === 'removed'}<span style="color: var(--color-danger)">-</span>
						{:else if r.status === 'changed'}<span style="color: var(--color-warning)">~</span>
						{/if}
					</td>
					<td class="px-3 py-1.5 whitespace-nowrap opacity-70">
						{#if r.old}
							<div class="flex flex-col">
								{#each resolveProbeDisplay(r.old.probes) as item, i (i)}
									{#if item.isReply}
										<span class="flex items-center gap-1">
											<span>{item.label}</span>
											{#if item.asn > 0}
												<span class="opacity-75">AS{item.asn}</span>
											{/if}
											{#if item.mpls.length > 0}
												<span
													class="rounded px-1 text-[10px]"
													style="background-color: color-mix(in oklab, var(--color-info) 16%, transparent); color: var(--color-info);"
													title={formatMplsDetail(item.mpls)}
												>
													MPLS {formatMplsShort(item.mpls)}
												</span>
											{/if}
										</span>
									{:else}
										<span>*</span>
									{/if}
								{/each}
							</div>
						{/if}
					</td>
					<td class="px-3 py-1.5 whitespace-nowrap">
						{#if r.new}
							<div class="flex flex-col">
								{#each resolveProbeDisplay(r.new.probes) as item, i (i)}
									{#if item.isReply}
										<span class="flex items-center gap-1">
											<span>{item.label}</span>
											{#if item.asn > 0}
												<span class="opacity-75">AS{item.asn}</span>
											{/if}
											{#if item.mpls.length > 0}
												<span
													class="rounded px-1 text-[10px]"
													style="background-color: color-mix(in oklab, var(--color-info) 16%, transparent); color: var(--color-info);"
													title={formatMplsDetail(item.mpls)}
												>
													MPLS {formatMplsShort(item.mpls)}
												</span>
											{/if}
										</span>
									{:else}
										<span>*</span>
									{/if}
								{/each}
							</div>
						{/if}
					</td>
					<td class="px-3 py-1.5 text-right whitespace-nowrap">
						{#if r.status === 'changed'}
							<div class="flex flex-col items-end line-through opacity-50">
								{#each r.old?.probes || [] as p, i (i)}
									<span>
										{p.ip || p.rttMs > 0
											? float32(p.rttMs) + ' ms'
											: '*'}{#if p.annotations.length > 0}
											{p.annotations.join(' ')}{/if}
									</span>
								{/each}
							</div>
							<div class="flex flex-col items-end text-(--color-success)">
								{#each r.new?.probes || [] as p, i (i)}
									<span title={p.annotations.map(annotationTooltip).join(', ')}>
										{p.ip || p.rttMs > 0
											? float32(p.rttMs) + ' ms'
											: '*'}{#if p.annotations.length > 0}
											{p.annotations.join(' ')}{/if}
									</span>
								{/each}
							</div>
						{:else}
							<div class="flex flex-col items-end">
								{#each (r.new || r.old)?.probes || [] as p, i (i)}
									<span title={p.annotations.map(annotationTooltip).join(', ')}>
										{p.ip || p.rttMs > 0
											? float32(p.rttMs) + ' ms'
											: '*'}{#if p.annotations.length > 0}
											{p.annotations.join(' ')}{/if}
									</span>
								{/each}
							</div>
						{/if}
					</td>
				</tr>
			{/each}
			{#if !changesOnly && trailingTimeoutSplit.trailing.length > 0 && !showTrailingTimeouts}
				{@const firstTtl = trailingTimeoutSplit.trailing[0].ttl}
				{@const lastTtl =
					trailingTimeoutSplit.trailing[trailingTimeoutSplit.trailing.length - 1].ttl}
				<tr class="border-t opacity-70" style="border-color: var(--color-border);">
					<td
						class="px-3 py-1.5 text-right whitespace-nowrap"
						style="color: var(--color-fg-muted);"
					>
						{firstTtl}–{lastTtl}
					</td>
					<td class="px-3 py-1.5" style="color: var(--color-fg-subtle);"></td>
					<td colspan="2" class="px-3 py-1.5" style="color: var(--color-fg-subtle);">
						* * * &middot; {trailingTimeoutSplit.trailing.length} unchanged timed-out hops
					</td>
					<td class="px-3 py-1.5 text-right">
						<button
							type="button"
							class="rounded px-2 py-0.5 text-[11px] hover:underline"
							style="background-color: var(--color-surface); color: var(--color-fg);"
							onclick={() => (showTrailingTimeouts = true)}
						>
							Show all
						</button>
					</td>
				</tr>
			{:else if !changesOnly && trailingTimeoutSplit.trailing.length > 0 && showTrailingTimeouts}
				<tr class="border-t opacity-70" style="border-color: var(--color-border);">
					<td colspan="5" class="px-3 py-1 text-right">
						<button
							type="button"
							class="rounded px-2 py-0.5 text-[11px] hover:underline"
							style="background-color: var(--color-surface); color: var(--color-fg);"
							onclick={() => (showTrailingTimeouts = false)}
						>
							Collapse trailing timeouts ({trailingTimeoutSplit.trailing.length})
						</button>
					</td>
				</tr>
			{/if}
		</tbody>
	</table>
</div>
