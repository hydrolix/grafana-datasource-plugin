// Jest setup provided by Grafana scaffolding
import './.config/jest-setup';

// The scaffold exposes Node's MessageChannel for React 19's scheduler, but the
// port the scheduler opens is never closed and keeps Jest workers alive ("A
// worker process has failed to exit gracefully"). Without it the scheduler
// falls back to setTimeout. Restore it if a test needs react-dom/server.
delete global.MessageChannel;
delete global.MessagePort;
