<script lang="ts">
	import { float32 } from '$lib/format';
	import type { Pb } from '$lib/grpc';

	interface Props {
		oldStats: Pb.PingStats;
		newStats: Pb.PingStats;
	}
	let { oldStats, newStats }: Props = $props();

	function diffStr(oldV: number | string, newV: number | string): string {
		if (oldV === newV) return `${newV}`;
		return `${oldV} → ${newV}`;
	}

	function formatDelta(oldVal: number, newVal: number, unit: string): string {
		const d = newVal - oldVal;
		if (Math.abs(d) < 0.0005) return '';
		const sign = d > 0 ? '+' : '-';
		return `${sign}${float32(Number(Math.abs(d).toPrecision(6)))}${unit}`;
	}

	function deltaColor(oldVal: number, newVal: number): string {
		if (newVal < oldVal) return 'var(--color-success)';
		if (newVal > oldVal) return 'var(--color-danger)';
		return 'var(--color-fg-muted)';
	}

	const lossClass = $derived(
		newStats.lossPct >= 50
			? 'text-(--color-danger)'
			: newStats.lossPct > 0
				? 'text-(--color-warning)'
				: 'text-(--color-success)'
	);

	const showMdev = $derived(oldStats.rttMdevMs > 0 || newStats.rttMdevMs > 0);
	const lossChanged = $derived(oldStats.lossPct !== newStats.lossPct);
	const minChanged = $derived(oldStats.rttMinMs !== newStats.rttMinMs);
	const avgChanged = $derived(oldStats.rttAvgMs !== newStats.rttAvgMs);
	const maxChanged = $derived(oldStats.rttMaxMs !== newStats.rttMaxMs);
	const mdevChanged = $derived(oldStats.rttMdevMs !== newStats.rttMdevMs);
</script>

<div class="grid grid-cols-2 gap-2.5 px-4 py-3 tabular-nums sm:grid-cols-4">
	<div
		class="flex flex-col justify-between rounded-lg border p-2.5"
		style="background-color: var(--color-bg-inset); border-color: var(--color-border);"
	>
		<div class="text-[10px] tracking-wider uppercase" style="color: var(--color-fg-subtle);">
			Loss
		</div>
		<div class="flex flex-wrap items-baseline gap-1.5 font-mono text-lg font-semibold">
			{#if lossChanged}
				<span class="text-xs font-normal line-through opacity-50">
					{float32(oldStats.lossPct)}%
				</span>
			{/if}
			<span class={lossClass}>{float32(newStats.lossPct)}%</span>
			{#if lossChanged}
				<span
					class="text-[11px] font-medium"
					style="color: {deltaColor(oldStats.lossPct, newStats.lossPct)};"
				>
					{formatDelta(oldStats.lossPct, newStats.lossPct, '%')}
				</span>
			{/if}
		</div>
		<div class="mt-1 font-mono text-xs" style="color: var(--color-fg-muted);">
			{diffStr(oldStats.packetsReceived, newStats.packetsReceived)} / {diffStr(
				oldStats.packetsSent,
				newStats.packetsSent
			)} pkts
		</div>
	</div>

	<div
		class="rounded-lg border p-2.5"
		style="background-color: var(--color-bg-inset); border-color: var(--color-border);"
	>
		<div class="text-[10px] tracking-wider uppercase" style="color: var(--color-fg-subtle);">
			RTT min
		</div>
		<div class="flex flex-wrap items-baseline gap-1.5 font-mono text-lg font-semibold">
			{#if minChanged}
				<span class="text-xs font-normal line-through opacity-50">
					{float32(oldStats.rttMinMs)}
				</span>
			{/if}
			<span>
				{float32(newStats.rttMinMs)}
				<span class="text-xs font-normal" style="color: var(--color-fg-muted);">ms</span>
			</span>
		</div>
		{#if minChanged}
			<div
				class="mt-0.5 font-mono text-[11px]"
				style="color: {deltaColor(oldStats.rttMinMs, newStats.rttMinMs)};"
			>
				{formatDelta(oldStats.rttMinMs, newStats.rttMinMs, ' ms')}
			</div>
		{/if}
	</div>

	<div
		class="rounded-lg border p-2.5"
		style="background-color: var(--color-bg-inset); border-color: var(--color-border);"
	>
		<div class="text-[10px] tracking-wider uppercase" style="color: var(--color-fg-subtle);">
			RTT avg
		</div>
		<div class="flex flex-wrap items-baseline gap-1.5 font-mono text-lg font-semibold">
			{#if avgChanged}
				<span class="text-xs font-normal line-through opacity-50">
					{float32(oldStats.rttAvgMs)}
				</span>
			{/if}
			<span>
				{float32(newStats.rttAvgMs)}
				<span class="text-xs font-normal" style="color: var(--color-fg-muted);">ms</span>
			</span>
		</div>
		{#if avgChanged}
			<div
				class="mt-0.5 font-mono text-[11px]"
				style="color: {deltaColor(oldStats.rttAvgMs, newStats.rttAvgMs)};"
			>
				{formatDelta(oldStats.rttAvgMs, newStats.rttAvgMs, ' ms')}
			</div>
		{/if}
		{#if showMdev}
			<div class="mt-0.5 font-mono text-xs" style="color: var(--color-fg-muted);">
				mdev
				{#if mdevChanged}
					<span class="line-through opacity-60">{float32(oldStats.rttMdevMs)}</span> →
				{/if}
				{float32(newStats.rttMdevMs)} ms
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
		<div class="flex flex-wrap items-baseline gap-1.5 font-mono text-lg font-semibold">
			{#if maxChanged}
				<span class="text-xs font-normal line-through opacity-50">
					{float32(oldStats.rttMaxMs)}
				</span>
			{/if}
			<span>
				{float32(newStats.rttMaxMs)}
				<span class="text-xs font-normal" style="color: var(--color-fg-muted);">ms</span>
			</span>
		</div>
		{#if maxChanged}
			<div
				class="mt-0.5 font-mono text-[11px]"
				style="color: {deltaColor(oldStats.rttMaxMs, newStats.rttMaxMs)};"
			>
				{formatDelta(oldStats.rttMaxMs, newStats.rttMaxMs, ' ms')}
			</div>
		{/if}
	</div>
</div>

{#if oldStats.target || newStats.target || oldStats.source || newStats.source}
	<div
		class="border-t px-4 py-2 font-mono text-xs"
		style="border-color: var(--color-border); color: var(--color-fg-muted);"
	>
		{#if oldStats.target || newStats.target}
			<span>
				target <span style="color: var(--color-fg);">
					{diffStr(oldStats.target || '—', newStats.target || '—')}
				</span>
			</span>
		{/if}
		{#if oldStats.source || newStats.source}
			<span class="ml-3">
				src <span style="color: var(--color-fg);">
					{diffStr(oldStats.source || '—', newStats.source || '—')}
				</span>
			</span>
		{/if}
	</div>
{/if}
