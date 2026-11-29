import { LookingGlassService } from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import { createClient, type Client, type Interceptor } from '@connectrpc/connect';
import { createGrpcWebTransport } from '@connectrpc/connect-web';
import { getEnv } from './env';

export * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';

/** Microversion pinned by the WebUI against LookingGlassService. */
export const API_VERSION = 'lookingglass 1.1';

const versionInterceptor: Interceptor = (next) => async (req) => {
	req.header.set('Api-Version', API_VERSION);
	return next(req);
};

let client: Client<typeof LookingGlassService> | null = null;

/** Returns the lazily-constructed singleton ConnectRPC client. */
export function LookingGlassClient(): Client<typeof LookingGlassService> {
	if (!client) {
		const { PUBLIC_GRPC_URL } = getEnv();
		client = createClient(
			LookingGlassService,
			createGrpcWebTransport({
				baseUrl: PUBLIC_GRPC_URL,
				useBinaryFormat: true,
				interceptors: [versionInterceptor]
			})
		);
	}
	return client;
}
