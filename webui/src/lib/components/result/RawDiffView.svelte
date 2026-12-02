<script lang="ts">
	import { onDestroy } from 'svelte';
	import DiffWorker from '$lib/workers/diff.worker.ts?worker';
	import type { DiffWorkerLine } from '$lib/workers/diff.worker';
	import Search from '@lucide/svelte/icons/search';
	import Loader from '../Loader.svelte';

	interface Props {
		oldStr: string;
		newStr: string;
		windowStep?: number;
	}

	let { oldStr, newStr, windowStep = 500 }: Props = $props();

	let diffLinesArr = $state<DiffWorkerLine[]>([]);
	let diffLoading = $state(false);
	let diffError = $state<string | null>(null);
	let diffWindowLimit = $state(500);
	let changesOnly = $state(false);
	let searchQuery = $state('');
	let diffWorker: Worker | null = null;
	let latestJobId = 0;

	$effect(() => {
		const prev = oldStr;
		const next = newStr;
		const jobId = ++latestJobId;

		diffLoading = true;
		diffError = null;
		diffLinesArr = [];
		diffWindowLimit = windowStep;

		if (!diffWorker) {
			diffWorker = new DiffWorker();
		}

		diffWorker.onmessage = (e) => {
			if (e.data.jobId !== latestJobId) return;
			if (e.data.type === 'success') {
				diffLinesArr = e.data.lines;
			} else {
				diffError = e.data.error;
			}
			diffLoading = false;
		};

		diffWorker.postMessage({ jobId, oldStr: prev, newStr: next });
	});

	onDestroy(() => {
		if (diffWorker) {
			diffWorker.terminate();
			diffWorker = null;
		}
	});

	const diffCounts = $derived.by(() => {
		let added = 0;
		let removed = 0;
		for (const part of diffLinesArr) {
			if (part.added) added++;
			else if (part.removed) removed++;
		}
		return { added, removed };
	});

	const filteredDiffLines = $derived.by(() => {
		const q = searchQuery.trim().toLowerCase();
		if (!changesOnly && !q) return diffLinesArr;
		return diffLinesArr.filter((part) => {
			if (changesOnly && !part.added && !part.removed) return false;
			if (q && !part.value.toLowerCase().includes(q)) return false;
			return true;
		});
	});

	const visibleDiffLines = $derived(filteredDiffLines.slice(0, diffWindowLimit));
	const hasMoreDiff = $derived(filteredDiffLines.length > diffWindowLimit);
</script>

{#if diffLoading}
	<div class="flex justify-center p-8"><Loader label="Computing diff…" size="sm" /></div>
{:else if diffError}
	<div class="p-4 text-sm" style="color: var(--color-danger);">
		Failed to compute diff: {diffError}
	</div>
{:else}
	<div
		class="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-1.5 font-mono text-xs"
		style="border-color: var(--color-border); color: var(--color-fg-muted);"
	>
		<div class="flex flex-wrap items-center gap-2">
			<span>{filteredDiffLines.length} lines</span>
			{#if diffCounts.added > 0}
				<span class="lg-badge lg-badge-success !px-1.5 !py-0 text-[10px]">
					+{diffCounts.added}
				</span>
			{/if}
			{#if diffCounts.removed > 0}
				<span class="lg-badge lg-badge-danger !px-1.5 !py-0 text-[10px]">
					-{diffCounts.removed}
				</span>
			{/if}
		</div>
		<div class="flex flex-wrap items-center gap-2">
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
			<div class="relative">
				<Search
					size={12}
					class="pointer-events-none absolute top-1/2 left-2 -translate-y-1/2 opacity-60"
				/>
				<input
					type="search"
					placeholder="Filter diff…"
					aria-label="Filter diff lines"
					bind:value={searchQuery}
					class="lg-input w-44 !py-0.5 !pl-7 font-mono text-xs"
				/>
			</div>
		</div>
	</div>
	<div
		class="flex-1 overflow-auto px-4 py-3 font-mono text-xs leading-relaxed whitespace-pre"
		style="background-color: var(--color-bg-inset); color: var(--color-fg);"
	>
		{#if visibleDiffLines.length === 0}
			<div class="py-6 text-center font-sans text-xs" style="color: var(--color-fg-muted);">
				No matching diff lines.
			</div>
		{:else}
			{#each visibleDiffLines as part, i (i)}
				<div
					style="color: {part.added
						? 'var(--color-success)'
						: part.removed
							? 'var(--color-danger)'
							: 'inherit'}; background-color: {part.added
						? 'color-mix(in oklab, var(--color-success) 15%, transparent)'
						: part.removed
							? 'color-mix(in oklab, var(--color-danger) 15%, transparent)'
							: 'transparent'};"
				>
					<span class="mr-1.5 inline-block w-3 opacity-75 select-none" aria-hidden="true">
						{part.added ? '+' : part.removed ? '-' : ' '}
					</span><span class="sr-only">
						{part.added ? 'Added: ' : part.removed ? 'Removed: ' : ''}
					</span>{part.value}
				</div>
			{/each}
		{/if}
	</div>
	{#if hasMoreDiff}
		<div
			class="flex items-center justify-between border-t px-4 py-2 text-xs"
			style="border-color: var(--color-border); color: var(--color-fg-muted); background-color: var(--color-bg);"
		>
			<span>
				Showing {diffWindowLimit.toLocaleString()} of {filteredDiffLines.length.toLocaleString()} diff
				lines
			</span>
			<button
				type="button"
				class="lg-btn lg-btn-ghost h-7 !px-2 text-xs"
				onclick={() => (diffWindowLimit += windowStep)}
			>
				Show more
			</button>
		</div>
	{/if}
{/if}
