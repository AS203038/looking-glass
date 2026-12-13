<script lang="ts">
	import type { Pb } from '$lib/grpc';
	import { float32 } from '$lib/format';
	import { pivotQuery } from '$lib/stores/query';
	import {
		annotationTooltip,
		formatMplsDetail,
		formatMplsShort,
		groupHopBranches,
		hasAnyMpls,
		respondingHopCount,
		splitTrailingTimeouts,
		traceMaxRtt
	} from '$lib/traceroute';

	interface Props {
		tp: Pb.TracerouteParsed;
	}
	let { tp }: Props = $props();

	let showTrailingTimeouts = $state(false);

	const split = $derived(splitTrailingTimeouts(tp.hops));
	const maxRtt = $derived(traceMaxRtt(tp.hops));
	const mplsPresent = $derived(hasAnyMpls(tp.hops));
	const respondingCount = $derived(respondingHopCount(tp.hops));
	const displayHops = $derived(
		showTrailingTimeouts || split.trailingTimeouts.length === 0 ? tp.hops : split.visibleHops
	);

	function rttBarColor(ms: number): string {
		if (ms >= 150) return 'var(--color-danger)';
		if (ms >= 50) return 'var(--color-warning)';
		return 'var(--color-accent)';
	}

	function rttTextColor(ms: number): string {
		if (ms >= 150) return 'var(--color-danger)';
		if (ms >= 50) return 'var(--color-warning)';
		return 'var(--color-fg)';
	}

	function rttBarPct(ms: number): number {
		if (ms <= 0) return 0;
		return Math.min(100, Math.max(4, Math.round((ms / maxRtt) * 100)));
	}
</script>

<div class="flex-1 overflow-auto">
	<table class="w-full font-mono text-xs tabular-nums">
		<thead
			class="sticky top-0 z-10"
			style="background-color: var(--color-bg-inset); color: var(--color-fg-subtle);"
		>
			<tr class="text-left">
				<th class="w-14 px-3 py-2 font-normal tracking-wider uppercase">TTL</th>
				<th class="px-3 py-2 font-normal tracking-wider uppercase">Hop</th>
				<th class="px-3 py-2 text-right font-normal tracking-wider uppercase">RTT</th>
			</tr>
		</thead>
		<tbody>
			{#each displayHops as hop, hi (hop.ttl + '-' + hi)}
				{@const grouped = groupHopBranches(hop.probes)}
				{#if grouped.allTimedOut}
					<tr class="border-t opacity-50" style="border-color: var(--color-border);">
						<td class="px-3 py-1.5 align-top" style="color: var(--color-fg-muted);">{hop.ttl}</td>
						<td class="px-3 py-1.5 align-top">
							<div class="flex flex-wrap items-center gap-1.5">
								<span style="color: var(--color-fg-subtle);">*</span>
								{#if grouped.hopMtu > 0}
									<span
										class="rounded px-1.5 py-0.5 text-[10px]"
										style="background-color: var(--color-surface); color: var(--color-fg-muted);"
										title="Path MTU reported on probe timeout"
									>
										MTU {grouped.hopMtu}
									</span>
								{/if}
							</div>
						</td>
						<td class="px-3 py-1.5 text-right align-top" style="color: var(--color-fg-subtle);">
							{#if grouped.lostCount > 0}
								{Array.from({ length: grouped.lostCount }, () => '*').join(' ')}
							{:else}
								*
							{/if}
						</td>
					</tr>
				{:else}
					{#each grouped.branches as branch, bi (bi)}
						<tr
							class="lg-table-row {bi === 0 ? 'border-t' : 'border-t border-dashed'}"
							style="border-color: {bi === 0
								? 'var(--color-border)'
								: 'color-mix(in oklab, var(--color-border) 55%, transparent)'};"
						>
							<td class="px-3 py-1.5 align-top" style="color: var(--color-fg-muted);">
								{#if bi === 0}
									{hop.ttl}
								{:else}
									<span
										class="select-none"
										style="color: var(--color-fg-subtle);"
										title="ECMP path"
									>
										↳
									</span>
								{/if}
							</td>
							<td class="px-3 py-1.5 align-top">
								<div class="flex flex-wrap items-center gap-x-2 gap-y-1">
									{#if branch.hostname && branch.ip && branch.hostname !== branch.ip}
										<span class="font-medium" style="color: var(--color-fg);">
											{branch.hostname}
										</span>
										<button
											type="button"
											class="lg-pivot"
											style="color: var(--color-fg-muted);"
											title={`Pivot: ping ${branch.ip} (Shift+Click to run)`}
											onclick={(e) =>
												pivotQuery({ command: 'ping', parameter: branch.ip, execute: e.shiftKey })}
										>
											{branch.ip}
										</button>
									{:else if branch.ip}
										<button
											type="button"
											class="lg-pivot"
											style="color: var(--color-fg);"
											title={`Pivot: ping ${branch.ip} (Shift+Click to run)`}
											onclick={(e) =>
												pivotQuery({ command: 'ping', parameter: branch.ip, execute: e.shiftKey })}
										>
											{branch.ip}
										</button>
									{:else if branch.hostname}
										<span style="color: var(--color-fg);">{branch.hostname}</span>
									{:else}
										<span style="color: var(--color-fg-subtle);">*</span>
									{/if}

									{#if branch.asn > 0}
										<button
											type="button"
											class="rounded px-1.5 py-0 text-[10px] hover:underline"
											style="background-color: var(--color-surface); color: var(--color-fg-muted);"
											title={`Pivot: bgp_aspath_regex _${branch.asn}_ (Shift+Click to run)`}
											onclick={(e) =>
												pivotQuery({
													command: 'bgp_aspath_regex',
													parameter: `_${branch.asn}_`,
													execute: e.shiftKey
												})}
										>
											AS{branch.asn}
										</button>
									{/if}

									{#if branch.mplsLabels.length > 0}
										<span
											class="inline-flex items-center rounded px-1.5 py-0 text-[10px] font-medium"
											style="background-color: color-mix(in oklab, var(--color-info) 16%, transparent); color: var(--color-info);"
											title={`MPLS stack: ${formatMplsDetail(branch.mplsLabels)}`}
										>
											MPLS {formatMplsShort(branch.mplsLabels)}
										</span>
									{/if}

									{#if branch.mtu > 0}
										<span
											class="rounded px-1.5 py-0 text-[10px]"
											style="background-color: var(--color-surface); color: var(--color-fg-muted);"
											title="Path MTU reported by hop"
										>
											MTU {branch.mtu}
										</span>
									{/if}

									{#if bi === 0 && grouped.lostCount > 0}
										<span
											class="rounded px-1 py-0 text-[10px]"
											style="background-color: color-mix(in oklab, var(--color-warning) 14%, transparent); color: var(--color-warning);"
											title={`${grouped.lostCount} probe(s) timed out on TTL ${hop.ttl}`}
										>
											{grouped.lostCount}×*
										</span>
									{/if}
								</div>
							</td>
							<td class="px-3 py-1.5 text-right align-top whitespace-nowrap">
								<div class="inline-flex items-center justify-end gap-2">
									<span style="color: var(--color-fg-muted);">
										{#each branch.rtts as r, ri (ri)}
											<span class:ml-2={ri > 0} style="color: {rttTextColor(r.rttMs)};">
												{ri > 0 ? ' ' : ''}{float32(r.rttMs)} ms{r.annotations.length > 0
													? ' '
													: ''}{#each r.annotations as flag, fi (fi)}<span
														class="rounded px-1 py-0 text-[10px] font-semibold"
														style="background-color: color-mix(in oklab, var(--color-danger) 16%, transparent); color: var(--color-danger);"
														title={annotationTooltip(flag)}
													>
														{flag}
													</span>{/each}
											</span>
										{/each}
									</span>
									{#if branch.avgRttMs > 0}
										<span
											class="hidden h-1.5 w-14 overflow-hidden rounded-full sm:inline-flex"
											style="background-color: var(--color-surface);"
											title={`Average RTT: ${float32(branch.avgRttMs)} ms`}
										>
											<span
												class="h-full rounded-full"
												style={`width: ${rttBarPct(branch.avgRttMs)}%; background-color: ${rttBarColor(branch.avgRttMs)};`}
											></span>
										</span>
									{/if}
								</div>
							</td>
						</tr>
					{/each}
				{/if}
			{/each}

			{#if split.trailingTimeouts.length > 0 && !showTrailingTimeouts}
				{@const firstTtl = split.trailingTimeouts[0].ttl}
				{@const lastTtl = split.trailingTimeouts[split.trailingTimeouts.length - 1].ttl}
				<tr class="border-t opacity-70" style="border-color: var(--color-border);">
					<td class="px-3 py-1.5 whitespace-nowrap" style="color: var(--color-fg-muted);">
						{firstTtl}–{lastTtl}
					</td>
					<td class="px-3 py-1.5" style="color: var(--color-fg-subtle);">
						* * * &middot; {split.trailingTimeouts.length} timed-out hops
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
			{:else if split.trailingTimeouts.length > 0 && showTrailingTimeouts}
				<tr class="border-t opacity-70" style="border-color: var(--color-border);">
					<td colspan="3" class="px-3 py-1 text-right">
						<button
							type="button"
							class="rounded px-2 py-0.5 text-[11px] hover:underline"
							style="background-color: var(--color-surface); color: var(--color-fg);"
							onclick={() => (showTrailingTimeouts = false)}
						>
							Collapse trailing timeouts ({split.trailingTimeouts.length})
						</button>
					</td>
				</tr>
			{/if}
		</tbody>
	</table>
</div>
{#if tp.target || tp.source || tp.hops.length > 0}
	<div
		class="flex flex-wrap items-center gap-x-4 gap-y-1 border-t px-4 py-2 font-mono text-xs"
		style="border-color: var(--color-border); color: var(--color-fg-muted);"
	>
		{#if tp.target}<span>target <span style="color: var(--color-fg);">{tp.target}</span></span>{/if}
		{#if tp.source}<span>source <span style="color: var(--color-fg);">{tp.source}</span></span>{/if}
		{#if tp.hops.length > 0}
			<span>
				hops <span style="color: var(--color-fg);">{respondingCount}/{tp.hops.length}</span>
			</span>
		{/if}
		{#if mplsPresent}
			<span
				class="rounded px-1.5 py-0 text-[10px] font-medium"
				style="background-color: color-mix(in oklab, var(--color-info) 16%, transparent); color: var(--color-info);"
			>
				MPLS
			</span>
		{/if}
	</div>
{/if}
