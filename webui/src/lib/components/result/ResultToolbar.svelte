<script lang="ts">
	import Check from '@lucide/svelte/icons/check';
	import Columns2 from '@lucide/svelte/icons/columns-2';
	import Copy from '@lucide/svelte/icons/copy';
	import Download from '@lucide/svelte/icons/download';
	import FileJson from '@lucide/svelte/icons/file-json';
	import Search from '@lucide/svelte/icons/search';
	import Table2 from '@lucide/svelte/icons/table-2';
	import FileText from '@lucide/svelte/icons/file-text';
	import FileDiff from '@lucide/svelte/icons/file-diff';

	export type ViewMode = 'structured' | 'raw';
	export type DiffViewMode = 'diff' | 'raw-split' | 'structured-split' | 'structured-diff';

	interface Props {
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

	function setCompareMode(fmt: 'structured' | 'raw', layout: 'diff' | 'split') {
		if (fmt === 'structured') {
			onDiffViewModeChange(layout === 'split' ? 'structured-split' : 'structured-diff');
		} else {
			onDiffViewModeChange(layout === 'split' ? 'raw-split' : 'diff');
		}
	}
</script>

<div
	class="flex flex-wrap items-center gap-2 border-b px-3 py-2"
	style="border-color: var(--color-border);"
>
	{#if comparing}
		{#if compareStructuredAvailable}
			<div
				class="inline-flex overflow-hidden rounded-md border"
				style="border-color: var(--color-border);"
				role="group"
				aria-label="Compare data format"
			>
				<button
					type="button"
					class="flex items-center gap-1 px-2 py-1 text-xs"
					class:font-semibold={compareFormat === 'structured'}
					style:background-color={compareFormat === 'structured'
						? 'var(--color-bg-inset)'
						: 'transparent'}
					onclick={() => setCompareMode('structured', compareLayout)}
					title="Compare structured tables"
				>
					<Table2 size={12} />
					Structured
				</button>
				<button
					type="button"
					class="flex items-center gap-1 px-2 py-1 text-xs"
					class:font-semibold={compareFormat === 'raw'}
					style:background-color={compareFormat === 'raw' ? 'var(--color-bg-inset)' : 'transparent'}
					onclick={() => setCompareMode('raw', compareLayout)}
					title={hasRaw ? 'Compare raw output' : 'Compare plain text'}
				>
					<FileText size={12} />
					{hasRaw ? 'Raw' : 'Text'}
				</button>
			</div>
		{/if}
		<div
			class="inline-flex overflow-hidden rounded-md border"
			style="border-color: var(--color-border);"
			role="group"
			aria-label="Compare layout"
		>
			<button
				type="button"
				class="flex items-center gap-1 px-2 py-1 text-xs"
				class:font-semibold={compareLayout === 'diff'}
				style:background-color={compareLayout === 'diff' ? 'var(--color-bg-inset)' : 'transparent'}
				onclick={() => setCompareMode(compareFormat, 'diff')}
				title="Unified diff view"
			>
				<FileDiff size={12} />
				Diff
			</button>
			<button
				type="button"
				class="flex items-center gap-1 px-2 py-1 text-xs"
				class:font-semibold={compareLayout === 'split'}
				style:background-color={compareLayout === 'split' ? 'var(--color-bg-inset)' : 'transparent'}
				onclick={() => setCompareMode(compareFormat, 'split')}
				title="Side-by-side comparison"
			>
				<Columns2 size={12} />
				Split
			</button>
		</div>
		<span class="ml-auto"></span>
	{:else}
		{#if canStructured}
			<div
				class="inline-flex overflow-hidden rounded-md border"
				style="border-color: var(--color-border);"
			>
				<button
					type="button"
					class="flex items-center gap-1 px-2 py-1 text-xs"
					class:font-semibold={viewMode === 'structured'}
					style:background-color={viewMode === 'structured'
						? 'var(--color-bg-inset)'
						: 'transparent'}
					onclick={() => onViewModeChange('structured')}
					title="Structured view"
				>
					<Table2 size={12} />
					Structured
				</button>
				<button
					type="button"
					class="flex items-center gap-1 px-2 py-1 text-xs"
					class:font-semibold={viewMode === 'raw'}
					style:background-color={viewMode === 'raw' ? 'var(--color-bg-inset)' : 'transparent'}
					onclick={() => onViewModeChange('raw')}
					title={hasRaw ? 'Raw output' : 'Plain text view'}
				>
					<FileText size={12} />
					{hasRaw ? 'Raw' : 'Text'}
				</button>
			</div>
			{#if parserLabel}
				<span
					class="font-mono text-[10px]"
					style="color: var(--color-fg-subtle);"
					title="Parser provenance"
				>
					via {parserLabel}
				</span>
			{/if}
		{:else if parserLabel}
			<span
				class="font-mono text-[10px]"
				style="color: var(--color-fg-subtle);"
				title="Parser attempted but produced no structured view"
			>
				parser: {parserLabel} (failed)
			</span>
		{/if}

		{#if !canStructured || viewMode === 'raw'}
			<div class="relative flex-1 sm:max-w-xs">
				<Search
					size={14}
					class="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 opacity-60"
				/>
				<input
					type="search"
					class="lg-input py-1.5 pl-8 text-xs"
					placeholder="Filter lines…"
					aria-label="Filter raw output lines"
					value={search}
					oninput={(e) => onSearchChange(e.currentTarget.value)}
				/>
			</div>
			<span class="ml-auto font-mono text-xs" style="color: var(--color-fg-subtle);">
				{filteredCount} / {totalCount} lines
			</span>
		{:else}
			<span class="ml-auto"></span>
		{/if}
	{/if}

	<button
		type="button"
		class="lg-btn lg-btn-outline h-8 !px-2.5 text-xs"
		disabled={isRunning}
		onclick={onCopy}
		title="Copy full output to clipboard"
	>
		{#if copied}
			<Check size={12} style="color: var(--color-success);" />
			Copied
		{:else}
			<Copy size={12} />
			Copy
		{/if}
	</button>
	<button
		type="button"
		class="lg-btn lg-btn-outline h-8 !px-2.5 text-xs"
		disabled={isRunning}
		onclick={onDownload}
		title="Download full output as .txt"
	>
		<Download size={12} />
		Download
	</button>
	{#if canStructured && onDownloadJson}
		<button
			type="button"
			class="lg-btn lg-btn-outline h-8 !px-2.5 text-xs"
			disabled={isRunning}
			onclick={onDownloadJson}
			title="Export structured payload as .json"
		>
			<FileJson size={12} />
			JSON
		</button>
	{/if}
</div>
