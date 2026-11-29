import type { Pb } from '$lib/grpc';
import { formatBgpAge } from '$lib/bgp';
import type { ParsedPayload } from '$lib/stores/query';
import { formatMplsWire } from '$lib/traceroute';

const ASCII_BLOB_CHUNK_ROWS = 2000;
const JSON_BLOB_STREAM_THRESHOLD = 5000;
const JSON_BLOB_CHUNK_ROWS = 2000;

function formatOriginCode(origin: string | undefined): string {
	switch ((origin ?? '').trim().toLowerCase()) {
		case 'igp':
		case 'i':
			return 'i';
		case 'egp':
		case 'e':
			return 'e';
		default:
			return '?';
	}
}

function padCol(val: string, width: number): string {
	return val.length >= width ? val : val.padEnd(width, ' ');
}

function formatBgpPathRowLines(p: Pb.BGPPath): string[] {
	const flag = p.best ? '*> ' : '*  ';
	const net = padCol(p.prefix || '—', 20);
	const nh = padCol(p.nexthop || '—', 18);
	const med = String(p.med ?? 0).padStart(7, ' ');
	const lp = String(p.localPref ?? 0).padStart(7, ' ');
	const asPath = (p.asPath ?? []).join(' ');
	const origin = formatOriginCode(p.origin);
	const pathTail = asPath ? `${asPath} ${origin}` : origin;
	const out = [`${flag}${net} ${nh} ${med} ${lp} ${pathTail}`];

	const details: string[] = [];
	if (p.communities?.length) {
		details.push(`Communities: ${p.communities.join(' ')}`);
	}
	if (p.largeCommunities?.length) {
		details.push(`Large: ${p.largeCommunities.join(' ')}`);
	}
	if (p.peerIp || p.peerAsn) {
		const peerStr = p.peerAsn ? `AS${p.peerAsn} ${p.peerIp}`.trim() : p.peerIp;
		details.push(`Peer: ${peerStr}`);
	}
	if ((p.ageSeconds ?? 0n) > 0n) {
		details.push(`Age: ${formatBgpAge(p.ageSeconds)}`);
	}
	if (details.length > 0) {
		out.push(`     ${details.join('  ')}`);
	}
	return out;
}

const BGP_PATHS_HEADER_LINES = [
	'Status codes: * valid, > best',
	'Origin codes: i - IGP, e - EGP, ? - incomplete',
	'',
	`   ${padCol('Network', 20)} ${padCol('Next Hop', 18)} ${'Metric'.padStart(7)} ${'LocPrf'.padStart(7)} Path`
];

function formatBgpSummaryLines(summary: Pb.BGPSummaryParsed): string[] {
	const lines: string[] = [];
	if (summary.routerId || summary.localAsn) {
		const rid = summary.routerId || '—';
		const asn = summary.localAsn ? String(summary.localAsn) : '—';
		lines.push(`BGP router identifier ${rid}, local AS number ${asn}`);
		lines.push('');
	}
	lines.push(
		`${padCol('Neighbor', 20)} ${padCol('AS', 10)} ${padCol('AF', 6)} ${padCol('Up/Down', 9)} ${padCol('State/PfxRcd', 16)} ${'PfxSent'.padStart(8)}  Description`
	);
	const peers = summary.peers ?? [];
	for (const peer of peers) {
		const af = (peer.addressFamily ?? '').replace(/-unicast$/i, '') || '—';
		const age = formatBgpAge(peer.uptimeSeconds ?? 0n);
		const isEstablished = peer.state?.trim().toLowerCase().startsWith('established');
		const stateOrPfx = isEstablished
			? String(peer.prefixesReceived ?? 0n)
			: peer.stateDetail
				? `${peer.state} (${peer.stateDetail})`
				: peer.state || '—';
		const sent = String(peer.prefixesSent ?? 0n).padStart(8, ' ');
		const desc = peer.description ? `  ${peer.description}` : '';
		lines.push(
			`${padCol(peer.peerIp || '—', 20)} ${padCol(String(peer.peerAsn ?? 0), 10)} ${padCol(af, 6)} ${padCol(age, 9)} ${padCol(stateOrPfx, 16)} ${sent}${desc}`.trimEnd()
		);
	}
	lines.push('');
	lines.push(`${peers.length} peer(s)`);
	return lines;
}

function formatPingLines(stats: Pb.PingStats): string[] {
	const target = stats.target || '—';
	const header = stats.source ? `PING ${target} from ${stats.source}` : `PING ${target}`;
	const lines = [
		header,
		`packets: ${stats.packetsSent} sent, ${stats.packetsReceived} received, ${Math.round(stats.lossPct)}% loss`
	];
	if (stats.rttAvgMs > 0 || stats.rttMaxMs > 0) {
		const mdev = stats.rttMdevMs > 0 ? ` (mdev ${stats.rttMdevMs.toFixed(2)})` : '';
		lines.push(
			`rtt min/avg/max: ${stats.rttMinMs.toFixed(2)} / ${stats.rttAvgMs.toFixed(2)} / ${stats.rttMaxMs.toFixed(2)} ms${mdev}`
		);
	}
	return lines;
}

function probeResponderLabel(p: Pb.TracerouteProbe): string {
	const base =
		p.hostname && p.ip && p.hostname !== p.ip
			? `${p.hostname} (${p.ip})`
			: p.hostname || p.ip || '';
	const extras: string[] = [];
	if (p.asn > 0) extras.push(`[AS ${p.asn}]`);
	const mpls = formatMplsWire(p.mplsLabels ?? []);
	if (mpls) extras.push(mpls);
	if (p.mtu > 0) extras.push(`F=${p.mtu}`);
	if (extras.length === 0) return base;
	return base ? `${base} ${extras.join(' ')}` : extras.join(' ');
}

function formatTracerouteLines(tp: Pb.TracerouteParsed): string[] {
	const lines: string[] = [];
	if (tp.target || tp.source) {
		const hdr = tp.source
			? `traceroute to ${tp.target || '—'} from ${tp.source}`
			: `traceroute to ${tp.target || '—'}`;
		lines.push(hdr);
	}
	for (const hop of tp.hops ?? []) {
		const probes = hop.probes ?? [];
		const parts: string[] = [];
		let lastLabel = '';
		for (const p of probes) {
			const hasReply = Boolean(p.ip || p.hostname || p.rttMs > 0);
			if (!hasReply) {
				parts.push(p.mtu > 0 ? `* F=${p.mtu}` : '*');
				continue;
			}
			const label = probeResponderLabel(p);
			if (label && label !== lastLabel) {
				parts.push(label);
				lastLabel = label;
			}
			const ann = (p.annotations ?? []).length > 0 ? ` ${p.annotations.join(' ')}` : '';
			parts.push(`${p.rttMs.toFixed(1)} ms${ann}`);
		}
		if (parts.length === 0) {
			parts.push('*');
		}
		const ttl = String(hop.ttl).padStart(2, ' ');
		lines.push(` ${ttl}  ${parts.join('  ')}`.trimEnd());
	}
	return lines;
}

/** Formats a parsed payload as canonical, vendor-neutral CLI ASCII lines. */
export function formatParsedAsAsciiLines(parsed: ParsedPayload): string[] {
	switch (parsed.kind) {
		case 'bgp_paths': {
			const paths = parsed.data.paths ?? [];
			const lines = [...BGP_PATHS_HEADER_LINES];
			for (const p of paths) {
				lines.push(...formatBgpPathRowLines(p));
			}
			lines.push('');
			lines.push(`${paths.length} path(s)`);
			return lines;
		}
		case 'bgp_summary':
			return formatBgpSummaryLines(parsed.data);
		case 'ping':
			return formatPingLines(parsed.data);
		case 'traceroute':
			return formatTracerouteLines(parsed.data);
	}
}

/** Formats a parsed payload as a single canonical CLI ASCII string. */
export function formatParsedAsAscii(parsed: ParsedPayload): string {
	return formatParsedAsAsciiLines(parsed).join('\n') + '\n';
}

/** Builds a plain-text Blob in row chunks so huge BGP tables avoid single-string limits. */
export function formatParsedAsAsciiBlob(parsed: ParsedPayload): Blob {
	if (parsed.kind !== 'bgp_paths') {
		return new Blob([formatParsedAsAscii(parsed)], { type: 'text/plain' });
	}
	const paths = parsed.data.paths ?? [];
	const parts: string[] = [BGP_PATHS_HEADER_LINES.join('\n') + '\n'];
	for (let i = 0; i < paths.length; i += ASCII_BLOB_CHUNK_ROWS) {
		const slice = paths.slice(i, i + ASCII_BLOB_CHUNK_ROWS);
		const chunkLines: string[] = [];
		for (const p of slice) {
			chunkLines.push(...formatBgpPathRowLines(p));
		}
		parts.push(chunkLines.join('\n') + '\n');
	}
	parts.push(`\n${paths.length} path(s)\n`);
	return new Blob(parts, { type: 'text/plain' });
}

function bigintReplacer(_k: string, v: unknown): unknown {
	return typeof v === 'bigint' ? v.toString() : v;
}

/** Builds a JSON Blob safely even for 600k+ BGP paths without exceeding JS string limits. */
export function formatParsedAsJsonBlob(parsed: ParsedPayload): Blob {
	if (
		parsed.kind === 'bgp_paths' &&
		(parsed.data.paths?.length ?? 0) > JSON_BLOB_STREAM_THRESHOLD
	) {
		const paths = parsed.data.paths;
		const parts: string[] = ['{"paths":[\n'];
		for (let i = 0; i < paths.length; i += JSON_BLOB_CHUNK_ROWS) {
			const end = Math.min(i + JSON_BLOB_CHUNK_ROWS, paths.length);
			const chunk: string[] = [];
			for (let j = i; j < end; j++) {
				const serialized = JSON.stringify(paths[j], bigintReplacer);
				chunk.push(j + 1 < paths.length ? `  ${serialized},` : `  ${serialized}`);
			}
			parts.push(chunk.join('\n') + '\n');
		}
		parts.push(']}\n');
		return new Blob(parts, { type: 'application/json' });
	}
	const json = JSON.stringify(parsed.data, bigintReplacer, 2);
	return new Blob([json], { type: 'application/json' });
}
