import grpc from 'k6/net/grpc';
import { check } from 'k6';

const client = new grpc.Client();
// Run from the repository root so this relative path resolves.
client.load([], 'api/proto/v1/ratel.proto');

const address = __ENV.RATEL_ADDR || 'localhost:50051';

export const options = {
  vus: Number(__ENV.VUS || 20),
  duration: __ENV.DURATION || '30s',
  thresholds: {
    grpc_req_duration: ['p(95)<100'],
  },
};

export default function () {
  client.connect(address, { plaintext: true });
  const response = client.invoke('ratel.v1.RateLimiter/Allow', {
    key: `k6-${__VU}-${__ITER}`,
    route: 'GET /load',
    tenant: 'k6',
    cost: 1,
  });
  client.close();

  check(response, {
    'status is OK': (r) => r && r.status === grpc.StatusOK,
    'response has a decision': (r) => r && r.message && typeof r.message.allowed === 'boolean',
  });
}
