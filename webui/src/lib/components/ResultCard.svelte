<script lang="ts">
	import { fade } from 'svelte/transition';
	import {
		cancelRouter,
		loadMorePeerRoutes,
		rerunRouter,
		type ExecResult
	} from '$lib/stores/query';
	import {
		formatParsedAsAscii,
		formatParsedAsAsciiBlob,
		formatParsedAsAsciiLines,
		formatParsedAsJsonBlob
	} from '$lib/formatAscii';
	import { Pb } from '$lib/grpc';
	import { history } from '$lib/stores/history';
	import { now, relativeTime, absoluteTime, isoTime } from '$lib/time';
	import { transitionDuration } from '$lib/motion';
	import Loader from './Loader.svelte';
	import ResultToolbar, { type DiffViewMode, type ViewMode } from './result/ResultToolbar.svelte';
	import RawOutputView from './result/RawOutputView.svelte';
	import RawDiffView from './result/RawDiffView.svelte';
	import StructuredView from './result/StructuredView.svelte';
	import CircleX from '@lucide/svelte/icons/circle-x';
	import Clock from '@lucide/svelte/icons/clock';
	import MapPin from '@lucide/svelte/icons/map-pin';
	import RotateCcw from '@lucide/svelte/icons/rotate-ccw';
	import Square from '@lucide/svelte/icons/square';

	interface Props {
		result: ExecResult;
		singleRouter?: boolean;
		fillHeight?: boolean;
		compactHeader?: boolean;
	}
	let { result, singleRouter = false, fillHeight = false, compactHeader = false }: Props = $props();

	const WINDOW_STEP = 500;
	const decoder = new TextDecoder('utf-8', { fatal: false });

	let copied = $state(false);
	let search = $state('');
	let windowLimit = $state(WINDOW_STEP);
	let viewMode = $state<ViewMode>('structured');
	let compareEntryId = $state('');
	let diffViewMode = $state<DiffViewMode>('structured-diff');
	let elapsedSec = $state(0);

	const canStructured = $derived(result.parsed != null);
	const hasRawBytes = $derived((result.bytes?.byteLength ?? 0) > 0);
	const hasPartialData = $derived(result.parsed != null || hasRawBytes);

	$effect(() => {
		if (result.status !== 'running' || result.startedAt == null) {
			elapsedSec = 0;
			return;
		}
		const start = result.startedAt;
		const update = () => {
			elapsedSec = Math.max(0, Math.floor((Date.now() - start) / 1000));
		};
		update();
		const id = setInterval(update, 1000);
		return () => clearInterval(id);
	});

	const liveCountLabel = $derived.by(() => {
		if (result.parsed) {
			switch (result.parsed.kind) {
				case 'bgp_paths': {
					const n = result.parsed.data.paths.length;
					return `${n.toLocaleString()} path${n === 1 ? '' : 's'}`;
				}
				case 'bgp_summary': {
					const n = result.parsed.data.peers.length;
					return `${n.toLocaleString()} peer${n === 1 ? '' : 's'}`;
				}
				case 'traceroute': {
					const n = result.parsed.data.hops.length;
					return `${n} hop${n === 1 ? '' : 's'}`;
				}
				case 'ping': {
					const s = result.parsed.data;
					return `${s.packetsReceived}/${s.packetsSent} probes`;
				}
			}
		}
		if (result.bytes && result.bytes.byteLength > 0) {
			return result.bytes.byteLength >= 1024
				? `${Math.round(result.bytes.byteLength / 1024)} KiB`
				: `${result.bytes.byteLength} B`;
		}
		return '';
	});

	const pastRuns = $derived.by(() => {
		if (!result || !result.timestamp) return [];
		const matches: { entryId: string; timestamp: Date; result: ExecResult }[] = [];
		for (const h of $history) {
			if (h.command === result.queryCommand && h.parameter === result.queryParameter) {
				const pastRes = h.results[result.routerId];
				if (!pastRes || !pastRes.timestamp) continue;
				if (pastRes.timestamp.getTime() === result.timestamp.getTime()) continue;
				if (pastRes.status === 'done') {
					matches.push({ entryId: h.id, timestamp: h.timestamp, result: pastRes });
				}
			}
		}
		return matches.sort((a, b) => b.timestamp.getTime() - a.timestamp.getTime());
	});

	const compareWith = $derived(pastRuns.find((r) => r.entryId === compareEntryId)?.result ?? null);

	$effect(() => {
		void result.timestamp;
		void result.routerId;
		compareEntryId = '';
		search = '';
		windowLimit = WINDOW_STEP;
	});

	$effect(() => {
		void compareEntryId;
		windowLimit = WINDOW_STEP;
	});

	function handleCompareChange(entryId: string) {
		compareEntryId = entryId;
		search = '';
	}

	function decode(bytes: Uint8Array | null | undefined): string {
		if (!bytes) return '';
		return decoder.decode(bytes);
	}

	function splitLines(bytes: Uint8Array | null | undefined): string[] {
		if (!bytes) return [];
		return decode(bytes).replace(/\n+$/, '').split('\n');
	}

	function looksLikeJSON(bytes: Uint8Array | null | undefined): boolean {
		if (!bytes) return false;
		for (let i = 0; i < bytes.byteLength; i++) {
			const b = bytes[i];
			if (b === 0x20 || b === 0x09 || b === 0x0a || b === 0x0d) continue;
			return b === 0x7b;
		}
		return false;
	}

	function getTextString(r: ExecResult): string {
		if (r.bytes && r.bytes.byteLength > 0) {
			return decode(r.bytes);
		}
		return r.parsed ? formatParsedAsAscii(r.parsed) : '';
	}

	function getTextLines(r: ExecResult): string[] {
		if (r.bytes && r.bytes.byteLength > 0) {
			return splitLines(r.bytes);
		}
		return r.parsed ? formatParsedAsAsciiLines(r.parsed) : [];
	}

	const needsTextLines = $derived(
		(compareWith !== null && (diffViewMode === 'diff' || diffViewMode === 'raw-split')) ||
			!canStructured ||
			viewMode === 'raw'
	);
	const lines = $derived(needsTextLines ? getTextLines(result) : []);
	const filteredLines = $derived.by(() => {
		const q = search.trim().toLowerCase();
		if (!q) return lines;
		return lines.filter((l) => l.toLowerCase().includes(q));
	});
	const visibleLines = $derived(filteredLines.slice(0, windowLimit));
	const hasMore = $derived(filteredLines.length > windowLimit);

	const compareLines = $derived(
		compareWith && (diffViewMode === 'diff' || diffViewMode === 'raw-split')
			? getTextLines(compareWith)
			: []
	);
	const filteredCompareLines = $derived.by(() => {
		const q = search.trim().toLowerCase();
		if (!q) return compareLines;
		return compareLines.filter((l) => l.toLowerCase().includes(q));
	});
	const visibleCompareLines = $derived(filteredCompareLines.slice(0, windowLimit));
	const hasMoreCompare = $derived(filteredCompareLines.length > windowLimit);

	const parserLabel = $derived.by(() => {
		switch (result.parserKind) {
			case Pb.ParserKind.TEXTFSM:
				return 'textfsm';
			case Pb.ParserKind.NATIVE_JSON:
				return 'native_json';
			case Pb.ParserKind.BUILTIN:
				return 'builtin';
			default:
				return '';
		}
	});

	function safeFileSegment(name: string): string {
		return name.replace(/[^a-zA-Z0-9._-]+/g, '_');
	}

	async function copyAll() {
		const text = getTextString(result);
		if (!text) return;
		try {
			await navigator.clipboard.writeText(text);
			copied = true;
			setTimeout(() => (copied = false), 1500);
		} catch (err) {
			console.error('Clipboard write failed:', err);
		}
	}

	function triggerDownload(blob: Blob, ext: string) {
		const url = URL.createObjectURL(blob);
		const a = document.createElement('a');
		const safeRouter = safeFileSegment(result.routerName);
		const safeCmd = safeFileSegment(result.resolvedCommand);
		a.href = url;
		a.download = `${safeRouter}-${safeCmd}-${new Date().toISOString().replace(/[:.]/g, '-')}.${ext}`;
		a.click();
		URL.revokeObjectURL(url);
	}

	function downloadTxt() {
		if (hasRawBytes && result.bytes) {
			triggerDownload(
				new Blob([result.bytes as unknown as BlobPart], { type: 'text/plain' }),
				'txt'
			);
			return;
		}
		if (!result.parsed) return;
		triggerDownload(formatParsedAsAsciiBlob(result.parsed), 'txt');
	}

	function formatDuration(ms: number): string {
		if (ms < 1000) return `${Math.round(ms)}ms`;
		return `${(ms / 1000).toFixed(1)}s`;
	}

	function downloadJson() {
		if (!result.parsed) return;
		triggerDownload(formatParsedAsJsonBlob(result.parsed), 'json');
	}

	const durationText = $derived(result.durationMs != null ? formatDuration(result.durationMs) : '');

	const awaitingFirstBytes = $derived(
		result.status === 'pending' ||
			(result.status === 'running' &&
				result.parsed == null &&
				((result.bytes?.byteLength ?? 0) === 0 || looksLikeJSON(result.bytes)))
	);
	const fatalError = $derived(result.status === 'error' && !hasPartialData);
</script>

<article
	id={`lg-result-${result.routerId}`}
	class="lg-card flex scroll-mt-3 flex-col overflow-hidden {fillHeight ? 'min-h-0 flex-1' : ''}"
	style={fillHeight ? undefined : 'max-height: calc(var(--sheet-body-height) - 2rem);'}
	in:fade={{ duration: transitionDuration(150) }}
>
	{#if awaitingFirstBytes || fatalError}
		<header
			class="flex flex-wrap items-center gap-2 border-b px-3 py-2"
			style="border-color: var(--color-border);"
		>
			<div class="flex min-w-0 items-center gap-2">
				{#if result.status === 'pending'}
					<span class="lg-badge lg-badge-sm">queued</span>
				{:else if result.status === 'running'}
					<span class="lg-badge lg-badge-info lg-badge-sm gap-1">
						<span
							class="h-1.5 w-1.5 animate-pulse rounded-full"
							style="background-color: currentColor;"
						></span>
						{#if result.retryAttempt > 0}
							retrying (#{result.retryAttempt})…
						{:else}
							streaming
							{#if elapsedSec > 0}
								<span class="font-mono opacity-80">· {elapsedSec}s</span>
							{/if}
						{/if}
					</span>
				{:else if result.errorKind === 'timeout'}
					<span class="lg-badge lg-badge-warning lg-badge-sm">
						<Clock size={10} />
						timed out
					</span>
				{:else if result.errorKind === 'canceled'}
					<span class="lg-badge lg-badge-sm">stopped</span>
				{:else}
					<span class="lg-badge lg-badge-danger lg-badge-sm">
						<CircleX size={10} />
						error
					</span>
				{/if}

				<span class="truncate font-semibold {compactHeader ? 'text-xs' : 'text-sm'}">
					{result.routerName}
				</span>

				{#if result.routerLocation}
					<span
						class="hidden items-center gap-0.5 text-[11px] capitalize sm:inline-flex"
						style="color: var(--color-fg-subtle);"
					>
						<MapPin size={10} class="opacity-60" />
						{result.routerLocation}
					</span>
				{/if}
			</div>

			<div class="ml-auto flex items-center gap-2">
				{#if result.timestamp}
					<time
						class="hidden font-mono text-[11px] sm:inline"
						style="color: var(--color-fg-subtle);"
						datetime={isoTime(result.timestamp)}
						title={absoluteTime(result.timestamp)}
					>
						{relativeTime(result.timestamp, $now)}
					</time>
				{/if}

				{#if result.durationMs != null}
					<span
						class="font-mono text-[11px]"
						style="color: var(--color-fg-subtle);"
						title="Query duration"
					>
						· {formatDuration(result.durationMs)}
					</span>
				{/if}

				{#if !singleRouter && result.status === 'running'}
					<button
						type="button"
						class="lg-btn lg-btn-ghost lg-btn-xs"
						style="color: var(--color-danger);"
						aria-label="Stop {result.routerName}"
						title="Stop streaming from {result.routerName}"
						onclick={() => cancelRouter(result.routerId)}
					>
						<Square size={10} />
						Stop
					</button>
				{:else if !singleRouter && result.status === 'error'}
					<button
						type="button"
						class="lg-btn lg-btn-ghost lg-btn-icon-sm"
						aria-label={`Re-run ${result.routerName}`}
						title={`Re-run query on ${result.routerName}`}
						onclick={() => void rerunRouter(result.routerId)}
					>
						<RotateCcw size={12} />
					</button>
				{/if}
			</div>
		</header>

		{#if awaitingFirstBytes}
			<div class="flex justify-center p-8">
				<Loader
					label={result.retryAttempt > 0 ? `retrying (${result.retryAttempt})` : result.status}
					size="sm"
				/>
			</div>
		{:else if result.errorKind === 'timeout'}
			<div
				class="flex items-start gap-2 p-4 text-sm"
				style="color: var(--color-warning); background-color: color-mix(in oklab, var(--color-warning) 10%, transparent);"
			>
				<Clock size={16} class="mt-0.5 shrink-0" />
				<span class="font-mono break-words whitespace-pre-wrap">{result.error}</span>
			</div>
		{:else}
			<div
				class="flex items-start gap-2 p-4 text-sm"
				style="color: var(--color-danger); background-color: color-mix(in oklab, var(--color-danger) 8%, transparent);"
			>
				<CircleX size={16} class="mt-0.5 shrink-0" />
				<span class="font-mono break-words whitespace-pre-wrap">{result.error}</span>
			</div>
		{/if}
	{:else}
		<ResultToolbar
			routerName={result.routerName}
			routerLocation={result.routerLocation}
			status={result.status}
			errorKind={result.errorKind}
			partial={result.partial}
			retryAttempt={result.retryAttempt}
			{liveCountLabel}
			{elapsedSec}
			cached={result.cached}
			timestamp={result.timestamp}
			{durationText}
			{singleRouter}
			{compactHeader}
			{pastRuns}
			{compareEntryId}
			onCompareChange={handleCompareChange}
			onCancelRouter={() => cancelRouter(result.routerId)}
			onRerunRouter={() => void rerunRouter(result.routerId)}
			comparing={compareWith !== null}
			{canStructured}
			compareHasParsed={compareWith?.parsed != null}
			hasRaw={hasRawBytes}
			isRunning={result.status === 'running'}
			{viewMode}
			{diffViewMode}
			{parserLabel}
			{search}
			filteredCount={filteredLines.length}
			totalCount={lines.length}
			{copied}
			onViewModeChange={(m) => (viewMode = m)}
			onDiffViewModeChange={(m) => (diffViewMode = m)}
			onSearchChange={(v) => (search = v)}
			onCopy={copyAll}
			onDownload={downloadTxt}
			onDownloadJson={downloadJson}
		/>

		{#if result.status === 'error' && hasPartialData}
			<div
				class="flex items-start gap-2 border-b px-3 py-1.5 text-xs"
				style={result.errorKind === 'error'
					? 'border-color: var(--color-border); color: var(--color-danger); background-color: color-mix(in oklab, var(--color-danger) 8%, transparent);'
					: 'border-color: var(--color-border); color: var(--color-warning); background-color: color-mix(in oklab, var(--color-warning) 10%, transparent);'}
			>
				<Clock size={13} class="mt-0.5 shrink-0" />
				<span class="font-mono break-words whitespace-pre-wrap">
					{result.error} — showing partial results
				</span>
			</div>
		{/if}

		{#if compareWith}
			{#if diffViewMode === 'diff'}
				<RawDiffView
					oldStr={getTextString(compareWith)}
					newStr={getTextString(result)}
					windowStep={WINDOW_STEP}
				/>
			{:else if diffViewMode === 'raw-split'}
				<RawOutputView
					split={true}
					{visibleLines}
					filteredCount={filteredLines.length}
					{visibleCompareLines}
					{hasMore}
					{hasMoreCompare}
					{windowLimit}
					windowStep={WINDOW_STEP}
					onShowMore={() => (windowLimit += WINDOW_STEP)}
				/>
			{:else if diffViewMode === 'structured-diff'}
				<StructuredView
					mode="diff"
					parsed={result.parsed}
					compareParsed={compareWith.parsed}
					routerId={result.routerId}
				/>
			{:else if diffViewMode === 'structured-split'}
				<StructuredView
					mode="split"
					parsed={result.parsed}
					compareParsed={compareWith.parsed}
					routerId={result.routerId}
					nextPageToken={result.nextPageToken}
					loadingMore={result.loadingMore}
					onLoadMore={() => void loadMorePeerRoutes(result.routerId)}
				/>
			{/if}
		{:else if canStructured && viewMode === 'structured' && result.parsed}
			<StructuredView
				mode="single"
				parsed={result.parsed}
				routerId={result.routerId}
				nextPageToken={result.nextPageToken}
				loadingMore={result.loadingMore}
				onLoadMore={() => void loadMorePeerRoutes(result.routerId)}
			/>
		{:else}
			<RawOutputView
				streaming={result.status === 'running'}
				{visibleLines}
				filteredCount={filteredLines.length}
				{hasMore}
				{windowLimit}
				windowStep={WINDOW_STEP}
				onShowMore={() => (windowLimit += WINDOW_STEP)}
			/>
		{/if}
	{/if}
</article>
