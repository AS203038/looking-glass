<script lang="ts">
	import type { Pb } from '$lib/grpc';
	import { float32 } from '$lib/format';

	interface Props {
		stats: Pb.PingStats;
	}
	let { stats }: Props = $props();

	const lossClass = $derived(
		stats.lossPct >= 50
			? 'text-(--color-danger)'
			: stats.lossPct > 0
				? 'text-(--color-warning)'
				: 'text-(--color-success)'
	);

	const deliveryPct = $derived(
		stats.packetsSent > 0
			? Math.max(0, Math.min(100, Math.round((stats.packetsReceived / stats.packetsSent) * 100)))
			: 0
	);

	const deliveryBarColor = $derived(
		stats.lossPct >= 50
			? 'var(--color-danger)'
			: stats.lossPct > 0
				? 'var(--color-warning)'
				: 'var(--color-success)'
	);

	const showRangeBar = $derived(stats.rttMaxMs > 0 && stats.rttMaxMs >= stats.rttMinMs);

	const avgMarkerPct = $derived.by(() => {
		const span = stats.rttMaxMs - stats.rttMinMs;
		if (span <= 0) return 50;
		return Math.max(2, Math.min(98, Math.round(((stats.rttAvgMs - stats.rttMinMs) / span) * 100)));
	});
</script>

<div class="grid grid-cols-2 gap-2.5 px-4 py-3 tabular-nums sm:grid-cols-4">
	<div
		class="flex flex-col justify-between rounded-lg border p-2.5"
		style="background-color: var(--color-bg-inset); border-color: var(--color-border);"
	>
		<div class="text-[10px] tracking-wider uppercase" style="color: var(--color-fg-subtle);">
			Loss
		</div>
		<div class="font-mono text-lg font-semibold {lossClass}">
			{float32(stats.lossPct)}%
		</div>
		<div class="mt-1 flex flex-col gap-1">
			<div class="text-xs" style="color: var(--color-fg-muted);">
				{stats.packetsReceived} / {stats.packetsSent} pkts
			</div>
			{#if stats.packetsSent > 0}
				<div
					class="h-1 w-full overflow-hidden rounded-full"
					style="background-color: var(--color-surface);"
					aria-hidden="true"
				>
					<div
						class="h-full rounded-full transition-[width]"
						style="width: {deliveryPct}%; background-color: {deliveryBarColor};"
					></div>
				</div>
			{/if}
		</div>
	</div>
	<div
		class="rounded-lg border p-2.5"
		style="background-color: var(--color-bg-inset); border-color: var(--color-border);"
	>
		<div class="text-[10px] tracking-wider uppercase" style="color: var(--color-fg-subtle);">
			RTT min
		</div>
		<div class="font-mono text-lg font-semibold">
			{stats.rttMinMs.toFixed(2)}
			<span class="text-xs font-normal" style="color: var(--color-fg-muted);">ms</span>
		</div>
	</div>
	<div
		class="rounded-lg border p-2.5"
		style="background-color: var(--color-bg-inset); border-color: var(--color-border);"
	>
		<div class="text-[10px] tracking-wider uppercase" style="color: var(--color-fg-subtle);">
			RTT avg
		</div>
		<div class="font-mono text-lg font-semibold">
			{stats.rttAvgMs.toFixed(2)}
			<span class="text-xs font-normal" style="color: var(--color-fg-muted);">ms</span>
		</div>
		{#if stats.rttMdevMs > 0}
			<div class="text-xs" style="color: var(--color-fg-muted);">
				± {stats.rttMdevMs.toFixed(2)}
			</div>
		{/if}
	</div>
	<div
		class="rounded-lg border p-2.5"
		style="background-color: var(--color-bg-inset); border-color: var(--color-border);"
	>
		<div class="text-[10px] tracking-wider uppercase" style="color: var(--color-fg-subtle);">
			RTT max
		</div>
		<div class="font-mono text-lg font-semibold">
			{stats.rttMaxMs.toFixed(2)}
			<span class="text-xs font-normal" style="color: var(--color-fg-muted);">ms</span>
		</div>
	</div>
</div>

{#if showRangeBar}
	<div class="flex items-center gap-3 px-4 pb-3 font-mono text-[11px] tabular-nums">
		<span style="color: var(--color-fg-subtle);">{stats.rttMinMs.toFixed(2)} ms</span>
		<div
			class="relative h-1.5 flex-1 rounded-full"
			style="background-color: var(--color-surface);"
			title={`RTT range: min ${stats.rttMinMs.toFixed(2)} ms, avg ${stats.rttAvgMs.toFixed(2)} ms, max ${stats.rttMaxMs.toFixed(2)} ms`}
		>
			<div
				class="absolute top-1/2 h-2.5 w-2.5 -translate-x-1/2 -translate-y-1/2 rounded-full border-2"
				style="left: {avgMarkerPct}%; background-color: var(--color-accent); border-color: var(--color-bg-elevated);"
			></div>
		</div>
		<span style="color: var(--color-fg-subtle);">{stats.rttMaxMs.toFixed(2)} ms</span>
	</div>
{/if}

{#if stats.target || stats.source}
	<div
		class="border-t px-4 py-2 font-mono text-xs"
		style="border-color: var(--color-border); color: var(--color-fg-muted);"
	>
		{#if stats.target}<span>
				target <span style="color: var(--color-fg);">{stats.target}</span>
			</span>{/if}
		{#if stats.source}<span class="ml-3">
				source <span style="color: var(--color-fg);">{stats.source}</span>
			</span>{/if}
	</div>
{/if}
