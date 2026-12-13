<script lang="ts">
	import Check from '@lucide/svelte/icons/check';
	import ChevronDown from '@lucide/svelte/icons/chevron-down';
	import Clock from '@lucide/svelte/icons/clock';
	import Columns2 from '@lucide/svelte/icons/columns-2';
	import Copy from '@lucide/svelte/icons/copy';
	import Download from '@lucide/svelte/icons/download';
	import FileDiff from '@lucide/svelte/icons/file-diff';
	import FileJson from '@lucide/svelte/icons/file-json';
	import FileText from '@lucide/svelte/icons/file-text';
	import MapPin from '@lucide/svelte/icons/map-pin';
	import RotateCcw from '@lucide/svelte/icons/rotate-ccw';
	import Search from '@lucide/svelte/icons/search';
	import Square from '@lucide/svelte/icons/square';
	import Table2 from '@lucide/svelte/icons/table-2';
	import X from '@lucide/svelte/icons/x';
	import { now, relativeTime, absoluteTime, isoTime } from '$lib/time';
	import { portal } from '$lib/portal';
	import type { ExecStatus, ErrorKind } from '$lib/stores/query';

	export type ViewMode = 'structured' | 'raw';
	export type DiffViewMode = 'diff' | 'raw-split' | 'structured-split' | 'structured-diff';

	interface PastRunOption {
		entryId: string;
		timestamp: Date;
	}

	interface Props {
		routerName: string;
		routerLocation?: string;
		status: ExecStatus;
		errorKind?: ErrorKind;
		partial?: boolean;
		retryAttempt?: number;
		liveCountLabel?: string;
		elapsedSec?: number;
		cached?: boolean;
		timestamp?: Date | null;
		durationText?: string;
		singleRouter?: boolean;
		compactHeader?: boolean;
		pastRuns?: PastRunOption[];
		compareEntryId?: string;
		onCompareChange?: (entryId: string) => void;
		onCancelRouter?: () => void;
		onRerunRouter?: () => void;
		comparing: boolean;
		canStructured: boolean;
		compareHasParsed: boolean;
		hasRaw?: boolean;
		isRunning?: boolean;
		viewMode: ViewMode;
		diffViewMode: DiffViewMode;
		parserLabel: string;
		search: string;
		filteredCount: number;
		totalCount: number;
		copied: boolean;
		onViewModeChange: (mode: ViewMode) => void;
		onDiffViewModeChange: (mode: DiffViewMode) => void;
		onSearchChange: (value: string) => void;
		onCopy: () => void;
		onDownload: () => void;
		onDownloadJson?: () => void;
	}

	let {
		routerName,
		routerLocation = '',
		status,
		errorKind,
		partial = false,
		retryAttempt = 0,
		liveCountLabel = '',
		elapsedSec = 0,
		cached = false,
		timestamp = null,
		durationText = '',
		singleRouter = false,
		compactHeader = false,
		pastRuns = [],
		compareEntryId = '',
		onCompareChange,
		onCancelRouter,
		onRerunRouter,
		comparing,
		canStructured,
		compareHasParsed,
		hasRaw = true,
		isRunning = false,
		viewMode,
		diffViewMode,
		parserLabel,
		search,
		filteredCount,
		totalCount,
		copied,
		onViewModeChange,
		onDiffViewModeChange,
		onSearchChange,
		onCopy,
		onDownload,
		onDownloadJson
	}: Props = $props();

	let exportOpen = $state(false);
	let exportWrapEl: HTMLDivElement | undefined = $state();
	let exportBtnEl: HTMLButtonElement | undefined = $state();
	let exportMenuEl: HTMLDivElement | undefined = $state();
	let exportAnchor = $state<{ top: number; bottom: number; right: number }>({
		top: 0,
		bottom: 0,
		right: 0
	});
	let exportMenuHeight = $state(84);

	const exportMenuPos = $derived.by(() => {
		const vw = typeof window !== 'undefined' ? window.innerWidth : 1024;
		const vh = typeof window !== 'undefined' ? window.innerHeight : 768;
		const margin = 8;
		const gap = 4;
		const right = Math.max(margin, vw - exportAnchor.right);
		const spaceBelow = vh - exportAnchor.bottom - margin;
		const spaceAbove = exportAnchor.top - margin;
		const effectiveH = exportMenuHeight > 0 ? exportMenuHeight : 84;
		const preferAbove = spaceBelow < effectiveH + gap && spaceAbove > spaceBelow;
		const top = preferAbove ? undefined : Math.max(margin, exportAnchor.bottom + gap);
		const bottom = preferAbove ? Math.max(margin, vh - exportAnchor.top + gap) : undefined;
		return { right, top, bottom };
	});

	function toggleExportMenu() {
		if (exportOpen) {
			exportOpen = false;
			return;
		}
		if (exportBtnEl) {
			const r = exportBtnEl.getBoundingClientRect();
			exportAnchor = { top: r.top, bottom: r.bottom, right: r.right };
		}
		exportOpen = true;
	}

	$effect(() => {
		if (!exportOpen || typeof window === 'undefined') return;
		const close = () => {
			exportOpen = false;
		};
		window.addEventListener('scroll', close, true);
		window.addEventListener('resize', close);
		return () => {
			window.removeEventListener('scroll', close, true);
			window.removeEventListener('resize', close);
		};
	});

	const compareStructuredAvailable = $derived(canStructured || compareHasParsed);
	const compareFormat = $derived<'structured' | 'raw'>(
		compareStructuredAvailable &&
			(diffViewMode === 'structured-diff' || diffViewMode === 'structured-split')
			? 'structured'
			: 'raw'
	);
	const compareLayout = $derived<'diff' | 'split'>(
		diffViewMode === 'raw-split' || diffViewMode === 'structured-split' ? 'split' : 'diff'
	);

	const showRawSearch = $derived(
		(!comparing && (!canStructured || viewMode === 'raw')) ||
			(comparing && diffViewMode === 'raw-split')
	);

	function setCompareMode(fmt: 'structured' | 'raw', layout: 'diff' | 'split') {
		if (fmt === 'structured') {
			onDiffViewModeChange(layout === 'split' ? 'structured-split' : 'structured-diff');
		} else {
			onDiffViewModeChange(layout === 'split' ? 'raw-split' : 'diff');
		}
	}

	function onWindowPointerDown(e: PointerEvent) {
		if (!exportOpen) return;
		const target = e.target as Node | null;
		if (exportWrapEl?.contains(target) || exportMenuEl?.contains(target)) return;
		exportOpen = false;
	}

	function onWindowKeyDown(e: KeyboardEvent) {
		if (exportOpen && e.key === 'Escape') {
			exportOpen = false;
		}
	}
</script>

<svelte:window onpointerdown={onWindowPointerDown} onkeydown={onWindowKeyDown} />

<header
	class="flex flex-wrap items-center gap-x-2 gap-y-1.5 border-b px-3 py-2"
	style="border-color: var(--color-border);"
>
	<div class="flex min-w-0 items-center gap-1.5">
		{#if status === 'done'}
			<span
				class="lg-status-dot"
				style="background-color: var(--color-success);"
				title="Completed"
				aria-label="Done"
			></span>
		{:else if status === 'pending'}
			<span class="lg-badge lg-badge-sm">queued</span>
		{:else if status === 'running'}
			<span class="lg-badge lg-badge-info lg-badge-sm gap-1">
				<span class="h-1.5 w-1.5 animate-pulse rounded-full" style="background-color: currentColor;"
				></span>
				{#if retryAttempt > 0}
					retrying (#{retryAttempt})…
				{:else}
					streaming
					{#if liveCountLabel}
						<span class="font-mono">· {liveCountLabel}</span>
					{/if}
					{#if elapsedSec > 0}
						<span class="font-mono opacity-80">· {elapsedSec}s</span>
					{/if}
				{/if}
			</span>
		{:else if errorKind === 'timeout'}
			<span class="lg-badge lg-badge-warning lg-badge-sm">
				<Clock size={10} />
				timed out{partial ? ' (partial)' : ''}
			</span>
		{:else if errorKind === 'canceled'}
			<span class="lg-badge lg-badge-sm">stopped{partial ? ' (partial)' : ''}</span>
		{:else}
			<span class="lg-badge lg-badge-danger lg-badge-sm">
				error{partial ? ' (partial)' : ''}
			</span>
		{/if}

		<span class="truncate font-semibold {compactHeader ? 'text-xs' : 'text-sm'}">{routerName}</span>

		{#if routerLocation}
			<span
				class="hidden items-center gap-0.5 text-[11px] capitalize sm:inline-flex"
				style="color: var(--color-fg-subtle);"
			>
				<MapPin size={10} class="opacity-60" />
				{routerLocation}
			</span>
		{/if}

		{#if cached}
			<span class="lg-badge lg-badge-info lg-badge-sm tracking-wider uppercase">Cached</span>
		{/if}

		{#if timestamp}
			<time
				class="hidden font-mono text-[11px] md:inline"
				style="color: var(--color-fg-subtle);"
				datetime={isoTime(timestamp)}
				title={absoluteTime(timestamp)}
			>
				· {relativeTime(timestamp, $now)}
			</time>
		{/if}

		{#if durationText}
			<span
				class="hidden font-mono text-[11px] md:inline"
				style="color: var(--color-fg-subtle);"
				title="Query duration"
			>
				· {durationText}
			</span>
		{/if}
	</div>

	<div class="ml-auto flex flex-wrap items-center gap-1.5">
		{#if comparing}
			{#if compareStructuredAvailable}
				<div class="lg-segmented" role="group" aria-label="Compare data format">
					<button
						type="button"
						class="lg-segmented-btn"
						data-active={compareFormat === 'structured'}
						onclick={() => setCompareMode('structured', compareLayout)}
						title="Compare structured tables"
					>
						<Table2 size={12} />
						Structured
					</button>
					<button
						type="button"
						class="lg-segmented-btn"
						data-active={compareFormat === 'raw'}
						onclick={() => setCompareMode('raw', compareLayout)}
						title={hasRaw ? 'Compare raw output' : 'Compare plain text'}
					>
						<FileText size={12} />
						{hasRaw ? 'Raw' : 'Text'}
					</button>
				</div>
			{/if}
			<div class="lg-segmented" role="group" aria-label="Compare layout">
				<button
					type="button"
					class="lg-segmented-btn"
					data-active={compareLayout === 'diff'}
					onclick={() => setCompareMode(compareFormat, 'diff')}
					title="Unified diff view"
				>
					<FileDiff size={12} />
					Diff
				</button>
				<button
					type="button"
					class="lg-segmented-btn"
					data-active={compareLayout === 'split'}
					onclick={() => setCompareMode(compareFormat, 'split')}
					title="Side-by-side comparison"
				>
					<Columns2 size={12} />
					Split
				</button>
			</div>
		{:else if canStructured}
			<div class="lg-segmented" role="group" aria-label="Output format">
				<button
					type="button"
					class="lg-segmented-btn"
					data-active={viewMode === 'structured'}
					onclick={() => onViewModeChange('structured')}
					title={parserLabel ? `Structured view (via ${parserLabel})` : 'Structured view'}
				>
					<Table2 size={12} />
					Structured
				</button>
				<button
					type="button"
					class="lg-segmented-btn"
					data-active={viewMode === 'raw'}
					onclick={() => onViewModeChange('raw')}
					title={hasRaw ? 'Raw output' : 'Plain text view'}
				>
					<FileText size={12} />
					{hasRaw ? 'Raw' : 'Text'}
				</button>
			</div>
		{:else if parserLabel}
			<span
				class="font-mono text-[10px]"
				style="color: var(--color-fg-subtle);"
				title="Parser attempted but produced no structured view"
			>
				parse failed ({parserLabel})
			</span>
		{/if}

		{#if showRawSearch}
			<div class="relative w-36 sm:w-44">
				<Search
					size={12}
					class="pointer-events-none absolute top-1/2 left-2 -translate-y-1/2 opacity-60"
				/>
				<input
					type="search"
					class="lg-input h-7 py-0.5 pl-7 text-xs"
					placeholder="Filter lines…"
					aria-label="Filter raw output lines"
					value={search}
					oninput={(e) => onSearchChange(e.currentTarget.value)}
				/>
			</div>
			<span class="font-mono text-[11px]" style="color: var(--color-fg-subtle);">
				{filteredCount}/{totalCount}
			</span>
		{/if}

		{#if pastRuns.length > 0 && onCompareChange}
			<div class="flex items-center gap-0.5">
				<select
					class="lg-input h-7 w-auto min-w-[92px] px-2 py-0.5 text-xs"
					style="background-color: var(--color-bg-inset);"
					aria-label="Compare with previous run"
					value={compareEntryId}
					onchange={(e) => onCompareChange(e.currentTarget.value)}
				>
					<option value="">Compare…</option>
					{#each pastRuns as past (past.entryId)}
						<option value={past.entryId}>vs {relativeTime(past.timestamp, $now)}</option>
					{/each}
				</select>
				{#if compareEntryId}
					<button
						type="button"
						class="lg-btn lg-btn-ghost lg-btn-icon-sm shrink-0"
						aria-label="Exit comparison mode"
						title="Exit comparison mode"
						onclick={() => onCompareChange('')}
					>
						<X size={13} />
					</button>
				{/if}
			</div>
		{/if}

		<button
			type="button"
			class="lg-btn lg-btn-outline lg-btn-sm"
			disabled={isRunning}
			onclick={onCopy}
			title="Copy full output to clipboard"
		>
			{#if copied}
				<Check size={12} style="color: var(--color-success);" />
				<span>Copied</span>
			{:else}
				<Copy size={12} />
				<span class="hidden sm:inline">Copy</span>
			{/if}
		</button>

		{#if canStructured && onDownloadJson}
			<div bind:this={exportWrapEl} class="relative">
				<button
					bind:this={exportBtnEl}
					type="button"
					class="lg-btn lg-btn-outline lg-btn-sm"
					disabled={isRunning}
					aria-haspopup="menu"
					aria-expanded={exportOpen}
					onclick={toggleExportMenu}
					title="Export output"
				>
					<Download size={12} />
					<span class="hidden sm:inline">Export</span>
					<ChevronDown size={11} class="opacity-60" />
				</button>
				{#if exportOpen}
					<div
						use:portal
						bind:this={exportMenuEl}
						bind:clientHeight={exportMenuHeight}
						role="menu"
						aria-label="Export options"
						class="lg-card fixed z-50 flex w-40 flex-col p-1 shadow-lg"
						style="right: {exportMenuPos.right}px; {exportMenuPos.top !== undefined
							? `top: ${exportMenuPos.top}px;`
							: `bottom: ${exportMenuPos.bottom}px;`}"
					>
						<button
							type="button"
							role="menuitem"
							class="flex items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-xs hover:bg-(--color-surface)"
							onclick={() => {
								exportOpen = false;
								onDownload();
							}}
						>
							<FileText size={13} class="opacity-70" />
							<span>Download .txt</span>
						</button>
						<button
							type="button"
							role="menuitem"
							class="flex items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-xs hover:bg-(--color-surface)"
							onclick={() => {
								exportOpen = false;
								onDownloadJson();
							}}
						>
							<FileJson size={13} class="opacity-70" />
							<span>Export .json</span>
						</button>
					</div>
				{/if}
			</div>
		{:else}
			<button
				type="button"
				class="lg-btn lg-btn-outline lg-btn-sm"
				disabled={isRunning}
				onclick={onDownload}
				title="Download full output as .txt"
			>
				<Download size={12} />
				<span class="hidden sm:inline">Download</span>
			</button>
		{/if}

		{#if !singleRouter && status === 'running' && onCancelRouter}
			<button
				type="button"
				class="lg-btn lg-btn-ghost lg-btn-xs"
				style="color: var(--color-danger);"
				aria-label="Stop {routerName}"
				title="Stop streaming from {routerName}"
				onclick={onCancelRouter}
			>
				<Square size={10} />
				Stop
			</button>
		{:else if !singleRouter && (status === 'done' || status === 'error') && onRerunRouter}
			<button
				type="button"
				class="lg-btn lg-btn-ghost lg-btn-icon-sm"
				aria-label={`Re-run ${routerName}`}
				title={`Re-run query on ${routerName}`}
				onclick={onRerunRouter}
			>
				<RotateCcw size={12} />
			</button>
		{/if}
	</div>
</header>
