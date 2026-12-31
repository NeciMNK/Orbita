// Application shell: resolves the session, then shows either the login page or
// the navigation with the selected page. The session state follows the API: any
// 401 response returns the user to the login page.
import {
  ApartmentOutlined,
  ApiOutlined,
  AuditOutlined,
  CloudServerOutlined,
  ClusterOutlined,
  DashboardOutlined,
  GlobalOutlined,
  HomeOutlined,
  LinkOutlined,
  LogoutOutlined,
  NodeIndexOutlined,
  SafetyCertificateOutlined,
  TeamOutlined,
  WalletOutlined,
} from '@ant-design/icons';
import {
  App as AntApp,
  Button,
  ConfigProvider,
  Flex,
  Layout,
  Menu,
  Spin,
  Tag,
  Typography,
  theme,
} from 'antd';
import { useCallback, useEffect, useState, useSyncExternalStore } from 'react';
import type { ComponentType, ReactNode } from 'react';
import { ApiError, errorMessage, getMe, logout, setUnauthorizedHandler } from './api/client';
import type { Session } from './api/client';
import { LoadError } from './components/LoadError';
import { SessionContext, canWrite } from './hooks/useSession';
import { AuditLogsPage } from './pages/AuditLogsPage';
import { CertificatesPage } from './pages/CertificatesPage';
import { ClusterPage } from './pages/ClusterPage';
import { DashboardPage } from './pages/DashboardPage';
import { HomeNetworksPage } from './pages/HomeNetworksPage';
import { HostsPage } from './pages/HostsPage';
import { LedgerPage } from './pages/LedgerPage';
import { LoginPage } from './pages/LoginPage';
import { NodesPage } from './pages/NodesPage';
import { ProtocolsPage } from './pages/ProtocolsPage';
import { RoutingPage } from './pages/RoutingPage';
import { SubscriptionsPage } from './pages/SubscriptionsPage';
import { TopologyPage } from './pages/TopologyPage';
import { UsersPage } from './pages/UsersPage';

interface Page {
  key: string;
  label: string;
  icon: ReactNode;
  component: ComponentType;
  /** Hidden from viewers, for whom the API would answer 403. */
  privileged?: boolean;
}

const PAGES: Page[] = [
  { key: 'dashboard', label: 'Dashboard', icon: <DashboardOutlined />, component: DashboardPage },
  { key: 'users', label: 'Users', icon: <TeamOutlined />, component: UsersPage },
  { key: 'ledger', label: 'Billing', icon: <WalletOutlined />, component: LedgerPage },
  { key: 'nodes', label: 'Nodes', icon: <CloudServerOutlined />, component: NodesPage },
  { key: 'hosts', label: 'Hosts', icon: <GlobalOutlined />, component: HostsPage },
  { key: 'routing', label: 'Routing', icon: <NodeIndexOutlined />, component: RoutingPage },
  { key: 'home-networks', label: 'Home networks', icon: <HomeOutlined />, component: HomeNetworksPage },
  { key: 'topology', label: 'Topology', icon: <ApartmentOutlined />, component: TopologyPage },
  { key: 'cluster', label: 'Cluster', icon: <ClusterOutlined />, component: ClusterPage },
  {
    key: 'certificates',
    label: 'Certificates',
    icon: <SafetyCertificateOutlined />,
    component: CertificatesPage,
  },
  { key: 'protocols', label: 'Protocols', icon: <ApiOutlined />, component: ProtocolsPage },
  {
    key: 'subscriptions',
    label: 'Subscriptions',
    icon: <LinkOutlined />,
    component: SubscriptionsPage,
  },
  {
    key: 'audit-logs',
    label: 'Audit log',
    icon: <AuditOutlined />,
    component: AuditLogsPage,
    privileged: true,
  },
];

function subscribeToHash(onChange: () => void) {
  window.addEventListener('hashchange', onChange);
  return () => window.removeEventListener('hashchange', onChange);
}

function readHash() {
  return window.location.hash;
}

interface ShellProps {
  session: Session;
  onLoggedOut: () => void;
}

function Shell({ session, onLoggedOut }: ShellProps) {
  const { message } = AntApp.useApp();
  const [loggingOut, setLoggingOut] = useState(false);
  // The page lives in the URL hash, so reload and the back button work.
  const hash = useSyncExternalStore(subscribeToHash, readHash);
  const pages = PAGES.filter((item) => !item.privileged || canWrite(session));
  const page = pages.find(({ key }) => hash === `#${key}`) ?? pages[0];
  const PageComponent = page.component;

  const handleLogout = async () => {
    setLoggingOut(true);
    try {
      await logout();
      onLoggedOut();
    } catch (error) {
      // Stay logged in on failure: the session is still valid on the server, and
      // the user must not believe otherwise. A 401 is handled globally.
      message.error(errorMessage(error));
      setLoggingOut(false);
    }
  };

  return (
    <Layout style={{ minHeight: '100vh' }}>
      <Layout.Sider breakpoint="lg" collapsible>
        <Typography.Title level={4} ellipsis style={{ margin: 0, padding: 16 }}>
          Orbita
        </Typography.Title>
        <Menu
          theme="dark"
          mode="inline"
          selectedKeys={[page.key]}
          items={pages.map(({ key, label, icon }) => ({ key, label, icon }))}
          onClick={({ key }) => {
            window.location.hash = key;
          }}
        />
      </Layout.Sider>
      <Layout.Content style={{ padding: 24, minWidth: 0 }}>
        <Flex wrap align="center" justify="space-between" gap="small" style={{ marginBottom: 16 }}>
          <Typography.Title level={3} style={{ margin: 0 }}>
            {page.label}
          </Typography.Title>
          <Flex align="center" gap="small">
            <Typography.Text>{session.username}</Typography.Text>
            <Tag>{session.role}</Tag>
            <Button
              icon={<LogoutOutlined />}
              loading={loggingOut}
              onClick={() => void handleLogout()}
            >
              Log out
            </Button>
          </Flex>
        </Flex>
        <PageComponent />
      </Layout.Content>
    </Layout>
  );
}

/** Chooses between loading state, login page and shell. */
function SessionGate() {
  // undefined: not known yet; null: logged out.
  const [session, setSession] = useState<Session | null | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const [attempt, setAttempt] = useState(0);
  const clearSession = useCallback(() => setSession(null), []);

  useEffect(() => {
    setUnauthorizedHandler(clearSession);
    return () => setUnauthorizedHandler(() => {});
  }, [clearSession]);

  useEffect(() => {
    const controller = new AbortController();
    getMe(controller.signal).then(
      (me) => {
        if (!controller.signal.aborted) setSession(me);
      },
      (cause: unknown) => {
        // A 401 just means "logged out" and is handled by clearSession. Anything
        // else, such as an unreachable panel, must not look like a logout.
        if (controller.signal.aborted || (cause instanceof ApiError && cause.status === 401)) return;
        setError(errorMessage(cause));
      },
    );
    return () => controller.abort();
  }, [attempt]);

  if (session) {
    return (
      <SessionContext.Provider value={session}>
        <Shell session={session} onLoggedOut={clearSession} />
      </SessionContext.Provider>
    );
  }
  if (session === null) {
    return <LoginPage onLogin={setSession} />;
  }
  return (
    <Flex align="center" justify="center" style={{ minHeight: '100vh', padding: 16 }}>
      {error === undefined ? (
        <Spin size="large" />
      ) : (
        <LoadError
          what="the session"
          error={error}
          onRetry={() => {
            setError(undefined);
            setAttempt((value) => value + 1);
          }}
        />
      )}
    </Flex>
  );
}

export function App() {
  return (
    <ConfigProvider theme={{ algorithm: theme.darkAlgorithm }}>
      <AntApp>
        {/* Layout supplies the dark page background for all three states. */}
        <Layout style={{ minHeight: '100vh' }}>
          <SessionGate />
        </Layout>
      </AntApp>
    </ConfigProvider>
  );
}
