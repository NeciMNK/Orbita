// Application shell: resolves the session, then shows either the login page or the navigation
// with the selected page. The session state follows the API: any 401 response returns the user to
// the login page. The language wraps everything, so that the login page and the components of Ant
// Design follow it as well.
import {
  ApartmentOutlined,
  ApiOutlined,
  AuditOutlined,
  BarChartOutlined,
  CloudServerOutlined,
  ClusterOutlined,
  DashboardOutlined,
  FileTextOutlined,
  GlobalOutlined,
  HomeOutlined,
  LinkOutlined,
  LogoutOutlined,
  MenuFoldOutlined,
  NodeIndexOutlined,
  PushpinOutlined,
  ReadOutlined,
  SafetyCertificateOutlined,
  SearchOutlined,
  SettingOutlined,
  TeamOutlined,
  UserOutlined,
  WalletOutlined,
} from '@ant-design/icons';
import {
  App as AntApp,
  Button,
  ConfigProvider,
  Flex,
  Layout,
  Menu,
  Segmented,
  Spin,
  Tag,
  Tooltip,
  Typography,
  theme,
} from 'antd';
import enUS from 'antd/locale/en_US';
import ruRU from 'antd/locale/ru_RU';
import { useCallback, useEffect, useState } from 'react';
import type { ComponentType, ReactNode } from 'react';
import { ApiError, errorMessage, getMe, logout, setUnauthorizedHandler } from './api/client';
import type { Session } from './api/client';
import { CommandPalette } from './components/CommandPalette';
import type { PaletteItem } from './components/CommandPalette';
import { LoadError } from './components/LoadError';
import { OrbitaLogo } from './components/OrbitaLogo';
import { navigate, useHash } from './hooks/useHash';
import { SessionContext, canWrite } from './hooks/useSession';
import { I18nProvider, useI18n } from './i18n';
import type { Lang, MessageKey } from './i18n';
import { ApiDocsPage } from './pages/ApiDocsPage';
import { AuditLogsPage } from './pages/AuditLogsPage';
import { CertificatesPage } from './pages/CertificatesPage';
import { ClusterPage } from './pages/ClusterPage';
import { DashboardPage } from './pages/DashboardPage';
import { HomeNetworksPage } from './pages/HomeNetworksPage';
import { HostsPage } from './pages/HostsPage';
import { LedgerPage } from './pages/LedgerPage';
import { LoginPage } from './pages/LoginPage';
import { NodesPage } from './pages/NodesPage';
import { PanelSettingsPage } from './pages/PanelSettingsPage';
import { ProtocolsPage } from './pages/ProtocolsPage';
import { RoutingPage } from './pages/RoutingPage';
import { SquadsPage } from './pages/SquadsPage';
import { SubscriptionsPage } from './pages/SubscriptionsPage';
import { TopologyPage } from './pages/TopologyPage';
import { TrafficHistoryPage } from './pages/TrafficHistoryPage';
import { UsersPage } from './pages/UsersPage';
import { XrayConfigPage } from './pages/XrayConfigPage';

const COLLAPSED_KEY = 'orbita_sidebar_collapsed';

interface Page {
  key: string;
  label: MessageKey;
  icon: ReactNode;
  component: ComponentType;
  /** Hidden from viewers, for whom the API would answer 403. */
  privileged?: boolean;
  /**
   * Settings on the page that the quick search offers. A section is either the ID of an element,
   * to which the shell scrolls, or a tab that the page opens itself.
   */
  settings?: { label: MessageKey; section: string }[];
}

const PAGES: Page[] = [
  { key: 'dashboard', label: 'Dashboard', icon: <DashboardOutlined />, component: DashboardPage },
  { key: 'hosts', label: 'Hosts & Inbounds', icon: <GlobalOutlined />, component: HostsPage },
  { key: 'users', label: 'Users', icon: <UserOutlined />, component: UsersPage },
  { key: 'squads', label: 'Squads', icon: <TeamOutlined />, component: SquadsPage },
  {
    key: 'subscriptions',
    label: 'Subscriptions',
    icon: <LinkOutlined />,
    component: SubscriptionsPage,
    settings: [{ label: 'Routing presets', section: 'presets' }],
  },
  {
    key: 'ledger',
    label: 'Ledger',
    icon: <WalletOutlined />,
    component: LedgerPage,
    settings: [
      { label: 'Plans', section: 'plans' },
      { label: 'Webhooks', section: 'webhooks' },
    ],
  },
  { key: 'traffic-history', label: 'Traffic History', icon: <BarChartOutlined />, component: TrafficHistoryPage },
  { key: 'nodes', label: 'Nodes', icon: <CloudServerOutlined />, component: NodesPage },
  { key: 'topology', label: 'Topology', icon: <ApartmentOutlined />, component: TopologyPage },
  {
    key: 'routing',
    label: 'Routing',
    icon: <NodeIndexOutlined />,
    component: RoutingPage,
    settings: [
      { label: 'Cascades', section: 'cascades' },
      { label: 'AI Domains', section: 'ai-domains' },
      { label: 'Speed Tiers', section: 'speed-tiers' },
      { label: 'WARP per node', section: 'warp' },
    ],
  },
  { key: 'home-networks', label: 'Home networks', icon: <HomeOutlined />, component: HomeNetworksPage },
  {
    key: 'certificates',
    label: 'Certificates & Edge Proxy',
    icon: <SafetyCertificateOutlined />,
    component: CertificatesPage,
    settings: [
      { label: 'Edge Proxy (Ports 443 / 80)', section: 'edge-proxy' },
      { label: 'Panel outbound proxy', section: 'outbound-proxy' },
    ],
  },
  { key: 'xray-config', label: 'Xray Config', icon: <FileTextOutlined />, component: XrayConfigPage },
  { key: 'protocols', label: 'Protocols', icon: <ApiOutlined />, component: ProtocolsPage },
  {
    key: 'cluster',
    label: 'Cluster & Backups',
    icon: <ClusterOutlined />,
    component: ClusterPage,
    settings: [{ label: 'Backups & Recovery', section: 'backups' }],
  },
  {
    key: 'settings',
    label: 'Panel settings',
    icon: <SettingOutlined />,
    component: PanelSettingsPage,
    settings: [
      { label: 'GitHub updates', section: 'updates' },
      { label: 'Panel outbound proxy', section: 'proxy' },
      { label: 'Edge Proxy (Ports 443 / 80)', section: 'edge-proxy' },
      { label: 'Subscription settings', section: 'subscriptions' },
    ],
  },
  {
    key: 'audit-logs',
    label: 'Audit Logs',
    icon: <AuditOutlined />,
    component: AuditLogsPage,
    privileged: true,
  },
  { key: 'api-docs', label: 'API Docs', icon: <ReadOutlined />, component: ApiDocsPage },
];

// Browsers may block storage. The sidebar then simply starts expanded.
function storedCollapsed(): boolean {
  try {
    return window.localStorage.getItem(COLLAPSED_KEY) === '1';
  } catch {
    return false;
  }
}

function storeCollapsed(collapsed: boolean): void {
  try {
    window.localStorage.setItem(COLLAPSED_KEY, collapsed ? '1' : '0');
  } catch {
    // The choice then lasts until the page is reloaded.
  }
}

function LanguageSwitcher() {
  const { t, lang, setLang } = useI18n();
  return (
    <Segmented<Lang>
      aria-label={t('Language')}
      value={lang}
      onChange={setLang}
      options={[
        { value: 'ru', label: 'RU' },
        { value: 'en', label: 'EN' },
      ]}
    />
  );
}

interface ShellProps {
  session: Session;
  onLoggedOut: () => void;
}

function Shell({ session, onLoggedOut }: ShellProps) {
  const { t, tx } = useI18n();
  const { message } = AntApp.useApp();
  const [loggingOut, setLoggingOut] = useState(false);
  const [collapsed, setCollapsed] = useState(storedCollapsed);
  const [searching, setSearching] = useState(false);
  const hash = useHash();
  const pages = PAGES.filter((item) => !item.privileged || canWrite(session));
  const page = pages.find(({ key }) => hash.page === key) ?? pages[0];
  const PageComponent = page.component;

  useEffect(() => {
    const handleKey = (event: KeyboardEvent) => {
      // The code names the physical key: with a Russian layout, "key" would be a Cyrillic letter.
      if ((event.ctrlKey || event.metaKey) && !event.altKey && !event.shiftKey && event.code === 'KeyK') {
        event.preventDefault(); // browsers would focus their own search bar
        setSearching((open) => !open);
      }
    };
    window.addEventListener('keydown', handleKey);
    return () => window.removeEventListener('keydown', handleKey);
  }, []);

  useEffect(() => {
    if (hash.section) document.getElementById(hash.section)?.scrollIntoView();
  }, [hash.page, hash.section]);

  const toggleSidebar = () => {
    storeCollapsed(!collapsed);
    setCollapsed(!collapsed);
  };

  const paletteItems: PaletteItem[] = pages.flatMap(({ key, label, icon, settings = [] }) => [
    { target: key, label, icon },
    ...settings.map((setting) => ({
      target: `${key}/${setting.section}`,
      label: setting.label,
      parent: label,
      icon,
    })),
  ]);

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

  const toggleLabel = collapsed ? t('Pin the sidebar open') : t('Collapse the sidebar');

  return (
    <Layout style={{ minHeight: '100vh' }}>
      <Layout.Sider
        width={270}
        collapsed={collapsed}
        breakpoint="lg"
        // Not stored: a narrow window must not change the choice for wide ones.
        onBreakpoint={(narrow) => setCollapsed(narrow || storedCollapsed())}
        style={{ position: 'sticky', top: 0, height: '100vh', overflowY: 'auto' }}
      >
        <Flex
          vertical={collapsed}
          align="center"
          justify={collapsed ? 'center' : 'space-between'}
          gap="small"
          style={{ padding: 16 }}
        >
          <OrbitaLogo size={32} wordmark={!collapsed} />
          <Tooltip title={toggleLabel} placement="right">
            <Button
              type="text"
              icon={collapsed ? <PushpinOutlined /> : <MenuFoldOutlined />}
              aria-label={toggleLabel}
              aria-expanded={!collapsed}
              onClick={toggleSidebar}
            />
          </Tooltip>
        </Flex>
        <div style={{ padding: '0 12px 12px' }}>
          <Button
            block
            icon={<SearchOutlined />}
            aria-label={t('Quick search')}
            aria-keyshortcuts="Control+K Meta+K"
            onClick={() => setSearching(true)}
          >
            {!collapsed && (
              <Flex justify="space-between" style={{ flex: 1 }}>
                <span>{t('Search...')}</span>
                <Typography.Text type="secondary">Ctrl+K</Typography.Text>
              </Flex>
            )}
          </Button>
        </div>
        <Menu
          theme="dark"
          mode="inline"
          selectedKeys={[page.key]}
          items={pages.map(({ key, label, icon }) => ({ key, label: t(label), icon }))}
          onClick={({ key }) => navigate(key)}
        />
      </Layout.Sider>
      <Layout.Content style={{ padding: 24, minWidth: 0 }}>
        <Flex wrap align="center" justify="space-between" gap="small" style={{ marginBottom: 16 }}>
          <Typography.Title level={3} style={{ margin: 0 }}>
            {t(page.label)}
          </Typography.Title>
          <Flex align="center" gap="small">
            <LanguageSwitcher />
            <Typography.Text>{session.username}</Typography.Text>
            <Tag>{tx(session.role)}</Tag>
            <Button icon={<LogoutOutlined />} loading={loggingOut} onClick={() => void handleLogout()}>
              {t('Log out')}
            </Button>
          </Flex>
        </Flex>
        <PageComponent />
      </Layout.Content>
      {searching && (
        <CommandPalette
          items={paletteItems}
          onClose={() => setSearching(false)}
          onSelect={(target) => {
            setSearching(false);
            navigate(target);
          }}
        />
      )}
    </Layout>
  );
}

/** Chooses between loading state, login page and shell. */
function SessionGate() {
  const { t } = useI18n();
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
    return (
      <>
        <div style={{ position: 'absolute', top: 16, right: 16 }}>
          <LanguageSwitcher />
        </div>
        <LoginPage onLogin={setSession} />
      </>
    );
  }
  return (
    <Flex align="center" justify="center" style={{ minHeight: '100vh', padding: 16 }}>
      {error === undefined ? (
        <Spin size="large" />
      ) : (
        <LoadError
          what={t('the session')}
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

/** Applies the theme, and the language to the texts that Ant Design brings itself. */
function LocalizedApp() {
  const { lang } = useI18n();
  return (
    <ConfigProvider locale={lang === 'ru' ? ruRU : enUS} theme={{ algorithm: theme.darkAlgorithm }}>
      <AntApp>
        {/* Layout supplies the dark page background for all three states. */}
        <Layout style={{ minHeight: '100vh' }}>
          <SessionGate />
        </Layout>
      </AntApp>
    </ConfigProvider>
  );
}

export function App() {
  return (
    <I18nProvider>
      <LocalizedApp />
    </I18nProvider>
  );
}
