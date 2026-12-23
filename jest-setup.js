// Jest setup provided by Grafana scaffolding
import './.config/jest-setup';

// The scaffold exposes Node's MessageChannel for React 19's scheduler. On React
// 18 it is not needed, and the port the scheduler opens keeps Jest workers alive
// ("A worker process has failed to exit gracefully"). Drop this with React 19.
delete global.MessageChannel;
delete global.MessagePort;
