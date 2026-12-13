<script lang="ts">
	import { fly } from 'svelte/transition';
	import {
		sheetState,
		dockHeight,
		toggleSheet,
		setSheetState,
		hideSheet,
		maxHeight,
		HEADER_RESERVED_PX
	} from '$lib/stores/sheet';
	import { results, lastRun, hasRun, isRunning, rerunLast, COMMANDS } from '$lib/stores/query';
	import type { ExecResult } from '$lib/stores/query';
	import { transitionDuration } from '$lib/motion';
	import ResultCard from './ResultCard.svelte';
	import ChevronUp from '@lucide/svelte/icons/chevron-up';
	import ChevronDown from '@lucide/svelte/icons/chevron-down';
	import GripHorizontal from '@lucide/svelte/icons/grip-horizontal';
	import LayoutGrid from '@lucide/svelte/icons/layout-grid';
	import Maximize2 from '@lucide/svelte/icons/maximize-2';
	import Minimize2 from '@lucide/svelte/icons/minimize-2';
	import PanelTop from '@lucide/svelte/icons/panel-top';
	import RotateCcw from '@lucide/svelte/icons/rotate-ccw';
	import X from '@lucide/svelte/icons/x';

	let innerHeight = $state(typeof window !== 'undefined' ? window.innerHeight : 992);
	let handleHeight = $state(40);
	let errorsOnly = $state(false);
	let layoutMode = $state<'grid' | 'tabs' | null>(null);
	let activeRouterId = $state('');

	const maxHeightCss = $derived(
		`calc(100dvh - ${HEADER_RESERVED_PX}px - ${Math.max(0, $dockHeight)}px)`
	);

	const ordered = $derived.by(() => {
		if ($lastRun?.routerOrder?.length) {
			const out: ExecResult[] = [];
			for (const id of $lastRun.routerOrder) {
				if ($results[id]) out.push($results[id]);
			}
			return out;
		}
		return Object.values($results);
	});

	const querySummary = $derived.by(() => {
		if (!$lastRun) return '';
		const label = COMMANDS.find((c) => c.value === $lastRun.command)?.label ?? $lastRun.command;
		return $lastRun.parameter ? `${label}: ${$lastRun.parameter}` : label;
	});

	const counts = $derived.by(() => {
		const c = { running: 0, done: 0, error: 0 };
		for (const r of ordered) {
			if (r.status === 'pending' || r.status === 'running') c.running++;
			else if (r.status === 'done') c.done++;
			else if (r.status === 'error') c.error++;
		}
		return c;
	});

	const progressPct = $derived.by(() => {
		if (ordered.length === 0) return 0;
		const finished = counts.done + counts.error;
		return Math.max(8, Math.round((finished / ordered.length) * 100));
	});

	$effect(() => {
		if (counts.error === 0) {
			errorsOnly = false;
		}
	});

	const effectiveLayout = $derived<'grid' | 'tabs'>(
		ordered.length <= 1 ? 'grid' : (layoutMode ?? (ordered.length >= 4 ? 'tabs' : 'grid'))
	);

	const displayedResults = $derived(
		errorsOnly ? ordered.filter((r) => r.status === 'error') : ordered
	);

	$effect(() => {
		if (displayedResults.length === 0) {
			activeRouterId = '';
			return;
		}
		if (!displayedResults.some((r) => r.routerId === activeRouterId)) {
			activeRouterId = displayedResults[0].routerId;
		}
	});

	const activeTabResult = $derived(
		displayedResults.find((r) => r.routerId === activeRouterId) ?? displayedResults[0] ?? null
	);

	function onTabKeyDown(e: KeyboardEvent, idx: number) {
		if (displayedResults.length <= 1) return;
		if (e.key === 'ArrowRight') {
			e.preventDefault();
			const next = displayedResults[(idx + 1) % displayedResults.length];
			activeRouterId = next.routerId;
			document.getElementById(`lg-tab-${next.routerId}`)?.focus();
		} else if (e.key === 'ArrowLeft') {
			e.preventDefault();
			const prev = displayedResults[(idx - 1 + displayedResults.length) % displayedResults.length];
			activeRouterId = prev.routerId;
			document.getElementById(`lg-tab-${prev.routerId}`)?.focus();
		}
	}

	function jumpToCard(routerId: string) {
		const el = document.getElementById(`lg-result-${routerId}`);
		if (el) el.scrollIntoView({ behavior: 'smooth', block: 'start' });
	}

	function statusDotColor(r: ExecResult): string {
		if (r.status === 'done') return 'var(--color-success)';
		if (r.status === 'running') return 'var(--color-info)';
		if (r.status === 'error') {
			return r.errorKind === 'timeout' ? 'var(--color-warning)' : 'var(--color-danger)';
		}
		return 'var(--color-fg-subtle)';
	}

	let dragHeightPx = $state(0);

	const maxPx = $derived(maxHeight(innerHeight, $dockHeight));
	const halfPx = $derived(Math.max(200, maxPx / 2));
	const peekPx = $derived(handleHeight || 40);

	const currentHeightPx = $derived.by(() => {
		if (dragging) return dragHeightPx;
		if ($sheetState === 'full') return maxPx;
		if ($sheetState === 'half') return halfPx;
		return peekPx;
	});

	const DRAG_THRESHOLD_PX = 4;
	let dragging = $state(false);
	let pointerActive = false;
	let wasDrag = false;
	let dragStartY = 0;
	let dragStartHeight = 0;

	function onHandlePointerDown(e: PointerEvent) {
		if (e.button !== undefined && e.button !== 0) return;
		pointerActive = true;
		wasDrag = false;
		dragStartY = e.clientY;
		dragStartHeight = currentHeightPx;
		try {
			(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
		} catch {
			/* no-op */
		}
	}

	function onHandlePointerMove(e: PointerEvent) {
		if (!pointerActive) return;
		const delta = dragStartY - e.clientY;

		if (!dragging) {
			if (Math.abs(delta) < DRAG_THRESHOLD_PX) return;
			dragging = true;
			wasDrag = true;
			dragHeightPx = dragStartHeight;
		}

		dragHeightPx = Math.max(peekPx, Math.min(maxPx, dragStartHeight + delta));
	}

	function endDrag(e: PointerEvent) {
		if (!pointerActive) return;
		pointerActive = false;
		if (dragging) {
			dragging = false;
			const dPeek = Math.abs(dragHeightPx - peekPx);
			const dHalf = Math.abs(dragHeightPx - halfPx);
			const dFull = Math.abs(dragHeightPx - maxPx);

			const min = Math.min(dPeek, dHalf, dFull);
			if (min === dFull) setSheetState('full');
			else if (min === dHalf) setSheetState('half');
			else setSheetState('peek');
		}
		try {
			(e.currentTarget as HTMLElement).releasePointerCapture(e.pointerId);
		} catch {
			/* no-op */
		}
	}

	function onHandleClick() {
		if (wasDrag) {
			wasDrag = false;
			return;
		}
		toggleSheet();
	}

	function onHandleKeyDown(e: KeyboardEvent) {
		if (e.key === 'ArrowUp') {
			e.preventDefault();
			if ($sheetState === 'peek') setSheetState('half');
			else if ($sheetState === 'half') setSheetState('full');
		} else if (e.key === 'ArrowDown') {
			e.preventDefault();
			if ($sheetState === 'full') setSheetState('half');
			else if ($sheetState === 'half') setSheetState('peek');
		}
	}
</script>

<svelte:window bind:innerHeight />

{#if $sheetState !== 'hidden' && $hasRun}
	<aside
		role="region"
		aria-label="Results"
		class="relative flex flex-col border-t backdrop-blur-md transition-[height]"
		style="background-color: color-mix(in oklab, var(--color-bg-mantle) 96%, transparent);
		       border-color: var(--color-border);
		       height: {currentHeightPx}px;
		       transition-duration: {dragging ? '0ms' : `${transitionDuration(200)}ms`};
		       transition-timing-function: cubic-bezier(0.4, 0, 0.2, 1);
		       max-height: {maxHeightCss};"
		in:fly={{ y: 16, duration: transitionDuration(160) }}
	>
		{#if $isRunning}
			<div
				class="pointer-events-none absolute top-0 right-0 left-0 z-20 h-0.5 overflow-hidden"
				style="background-color: color-mix(in oklab, var(--color-accent) 18%, transparent);"
				aria-hidden="true"
			>
				<div
					class="h-full transition-[width] duration-200"
					style="width: {progressPct}%; background-color: var(--color-accent);"
				></div>
			</div>
		{/if}
		<div
			role="toolbar"
			tabindex="-1"
			aria-label="Results controls"
			bind:offsetHeight={handleHeight}
			class="relative flex h-10 shrink-0 cursor-row-resize items-center gap-2 border-b px-4 select-none sm:h-9 sm:px-6"
			style="border-color: var(--color-border); touch-action: none; -webkit-user-select: none; -webkit-touch-callout: none;"
			onpointerdown={onHandlePointerDown}
			onpointermove={onHandlePointerMove}
			onpointerup={endDrag}
			onpointercancel={endDrag}
		>
			<GripHorizontal
				size={14}
				class="hidden shrink-0 opacity-40 sm:inline-block"
				aria-hidden="true"
			/>

			<button
				type="button"
				class="flex min-w-0 items-center gap-2 rounded py-0.5 pr-2 text-left text-xs hover:opacity-80"
				aria-expanded={$sheetState === 'half' || $sheetState === 'full'}
				aria-controls="lg-results-body"
				onkeydown={onHandleKeyDown}
				onclick={onHandleClick}
				title={$sheetState === 'half' || $sheetState === 'full'
					? 'Drag to resize. Click to collapse.'
					: 'Click to expand results. Drag to resize.'}
			>
				{#if $sheetState === 'half' || $sheetState === 'full'}
					<ChevronDown size={14} class="shrink-0 opacity-60" />
				{:else}
					<ChevronUp size={14} class="shrink-0 opacity-60" />
				{/if}
				<span class="shrink-0 font-semibold tracking-wide uppercase">Results</span>
				<span class="shrink-0" style="color: var(--color-fg-muted);">
					· {ordered.length} router{ordered.length === 1 ? '' : 's'}
				</span>
				{#if querySummary}
					<span
						class="hidden truncate font-mono text-[11px] sm:inline"
						style="color: var(--color-fg-subtle);"
						title={querySummary}
					>
						· {querySummary}
					</span>
				{/if}
			</button>

			<span class="ml-auto flex shrink-0 items-center gap-1.5" aria-live="polite">
				{#if counts.running > 0}
					<span class="lg-badge lg-badge-info lg-badge-sm">{counts.running} running</span>
				{/if}
				{#if counts.done > 0 && (counts.running > 0 || counts.error > 0)}
					<span class="lg-badge lg-badge-success lg-badge-sm">{counts.done} done</span>
				{/if}
				{#if counts.error > 0}
					<span class="lg-badge lg-badge-danger lg-badge-sm">{counts.error} failed</span>
				{/if}
			</span>

			{#if ordered.length > 1}
				<button
					type="button"
					class="lg-btn lg-btn-ghost lg-btn-sm shrink-0"
					aria-label={effectiveLayout === 'tabs' ? 'Switch to grid view' : 'Switch to tabbed view'}
					title={effectiveLayout === 'tabs'
						? 'Show all routers in grid'
						: 'Focus one router tab at a time'}
					onpointerdown={(e) => e.stopPropagation()}
					onclick={(e) => {
						e.stopPropagation();
						layoutMode = effectiveLayout === 'tabs' ? 'grid' : 'tabs';
					}}
				>
					{#if effectiveLayout === 'tabs'}
						<LayoutGrid size={13} />
						<span class="hidden sm:inline">Grid</span>
					{:else}
						<PanelTop size={13} />
						<span class="hidden sm:inline">Tabs</span>
					{/if}
				</button>
			{/if}

			{#if $lastRun}
				<button
					type="button"
					class="lg-btn lg-btn-ghost lg-btn-sm shrink-0"
					aria-label="Re-run query"
					title="Re-run query (captures a new snapshot to compare)"
					disabled={$isRunning}
					onpointerdown={(e) => e.stopPropagation()}
					onclick={(e) => {
						e.stopPropagation();
						void rerunLast();
					}}
				>
					<RotateCcw size={13} />
					<span class="hidden sm:inline">Re-run</span>
				</button>
			{/if}

			<button
				type="button"
				class="lg-btn lg-btn-ghost lg-btn-icon-sm shrink-0"
				aria-label={$sheetState === 'full' ? 'Restore half height' : 'Maximize results panel'}
				title={$sheetState === 'full' ? 'Restore half height' : 'Maximize results panel'}
				onpointerdown={(e) => e.stopPropagation()}
				onclick={(e) => {
					e.stopPropagation();
					setSheetState($sheetState === 'full' ? 'half' : 'full');
				}}
			>
				{#if $sheetState === 'full'}
					<Minimize2 size={13} />
				{:else}
					<Maximize2 size={13} />
				{/if}
			</button>

			<button
				type="button"
				class="lg-btn lg-btn-ghost lg-btn-icon-sm shrink-0"
				aria-label="Dismiss results panel"
				title="Dismiss"
				onpointerdown={(e) => e.stopPropagation()}
				onclick={(e) => {
					e.stopPropagation();
					hideSheet();
				}}
			>
				<X size={14} />
			</button>
		</div>

		{#if $sheetState === 'half' || $sheetState === 'full' || dragging}
			<div
				id="lg-results-body"
				class="flex min-h-0 flex-1 flex-col gap-2.5 overflow-y-auto px-3 py-2.5 sm:px-5 sm:py-3"
				style="overscroll-behavior: contain; --sheet-body-height: {currentHeightPx - peekPx}px;"
			>
				{#if ordered.length > 1}
					{#if effectiveLayout === 'tabs'}
						<div
							class="flex shrink-0 items-center justify-between gap-2 border-b"
							style="border-color: var(--color-border);"
						>
							<div
								class="flex min-w-0 flex-1 items-center gap-0.5 overflow-x-auto"
								role="tablist"
								aria-label="Router results"
								style="scrollbar-width: none;"
							>
								{#each displayedResults as r, idx (r.routerId)}
									{@const active = activeTabResult?.routerId === r.routerId}
									<button
										id={`lg-tab-${r.routerId}`}
										type="button"
										role="tab"
										aria-selected={active}
										tabindex={active ? 0 : -1}
										class="lg-tab"
										onclick={() => (activeRouterId = r.routerId)}
										onkeydown={(e) => onTabKeyDown(e, idx)}
									>
										<span
											class="lg-status-dot {r.status === 'running' ? 'animate-pulse' : ''}"
											style="background-color: {statusDotColor(r)};"
											aria-hidden="true"
										></span>
										<span>{r.routerName}</span>
									</button>
								{/each}
							</div>
							{#if counts.error > 0}
								<button
									type="button"
									class="lg-chip lg-chip-danger mb-1 shrink-0 py-0.5 text-[11px]"
									aria-pressed={errorsOnly}
									onclick={() => (errorsOnly = !errorsOnly)}
								>
									Errors only ({counts.error})
								</button>
							{/if}
						</div>
						{#if activeTabResult}
							<ResultCard result={activeTabResult} fillHeight={true} compactHeader={true} />
						{/if}
					{:else}
						<div
							class="flex shrink-0 flex-wrap items-center gap-1.5"
							role="navigation"
							aria-label="Jump to router result"
						>
							{#each ordered as r (r.routerId)}
								<button
									type="button"
									class="lg-chip py-0.5 text-[11px]"
									onclick={() => jumpToCard(r.routerId)}
									title={`Jump to ${r.routerName}`}
								>
									<span
										class="lg-status-dot {r.status === 'running' ? 'animate-pulse' : ''}"
										style="background-color: {statusDotColor(r)};"
										aria-hidden="true"
									></span>
									<span>{r.routerName}</span>
								</button>
							{/each}
							{#if counts.error > 0}
								<button
									type="button"
									class="lg-chip lg-chip-danger ml-auto py-0.5 text-[11px]"
									aria-pressed={errorsOnly}
									onclick={() => (errorsOnly = !errorsOnly)}
								>
									Errors only ({counts.error})
								</button>
							{/if}
						</div>

						<div
							class="grid w-full flex-1 items-start gap-3"
							style="grid-template-columns: repeat(auto-fit, minmax(min(100%, 40rem), 1fr));"
						>
							{#each displayedResults as r (r.routerId)}
								<ResultCard result={r} />
							{/each}
						</div>
					{/if}
				{:else}
					<div class="flex min-h-0 w-full flex-1 flex-col">
						{#each displayedResults as r (r.routerId)}
							<ResultCard result={r} singleRouter={true} fillHeight={true} compactHeader={true} />
						{/each}
					</div>
				{/if}
			</div>
		{/if}
	</aside>
{/if}
