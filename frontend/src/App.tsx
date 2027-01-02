// Application shell: resolves the session, then shows either the login page or the navigation
// with the selected page. The sidebar has the pages, two collapsible submenus whose items are
// sections of a page (navigation.tsx) or, in the settings, a page of its own, and a footer that
// stays visible. It is either pinned open or a narrow rail that opens above the page while it is in
// use, so that the page never moves under the pointer. The session state follows the API: any 401 response returns the user to
// the login page. The language wraps everything, so that the login page and the components of Ant
// Design follow it as well.
import {
  ApartmentOutlined,
  AuditOutlined,
  BarChartOutlined,
  CloudServerOutlined,
  ClusterOutlined,
  DashboardOutlined,
  FileTextOutlined,
  GithubOutlined,
  GlobalOutlined,
  HomeOutlined,
  LeftOutlined,
  LogoutOutlined,
  NodeIndexOutlined,
  ReadOutlined,
  RightOutlined,
  SearchOutlined,
  SettingOutlined,
  TeamOutlined,
  UserOutlined,
  WalletOutlined,
} from '@ant-design/icons';
import {
  App as AntApp,
  Badge,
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
import { useCallback, useEffect, useRef, useState } from 'react';
import type { ComponentType, ReactNode } from 'react';
import {
  ApiError,
  errorMessage,
  getMe,
  getSystemMetrics,
  getSystemUpdate,
  logout,
  setUnauthorizedHandler,
} from './api/client';
import type { Session } from './api/client';
import { CommandPalette } from './components/CommandPalette';
import type { PaletteItem } from './components/CommandPalette';
import { LoadError } from './components/LoadError';
import { OrbitaLogo } from './components/OrbitaLogo';
import { useApi } from './hooks/useApi';
import { navigate, useHash } from './hooks/useHash';
import { SessionContext, canWrite, isScoped } from './hooks/useSession';
import { I18nProvider, useI18n } from './i18n';
import type { Lang, MessageKey } from './i18n';
import { SCOPED_SETTINGS_SECTIONS, SETTINGS_SECTIONS, XRAY_SECTIONS, findSection } from './navigation';
import type { NavSection } from './navigation';
import { ApiDocsPage } from './pages/ApiDocsPage';
import { AuditLogsPage } from './pages/AuditLogsPage';
import { ClusterPage } from './pages/ClusterPage';
import { DashboardPage } from './pages/DashboardPage';
import { HomeNetworksPage } from './pages/HomeNetworksPage';
import { HostsPage } from './pages/HostsPage';
import { LedgerPage } from './pages/LedgerPage';
import { LoginPage } from './pages/LoginPage';
import { NodesPage } from './pages/NodesPage';
import { PanelSettingsPage } from './pages/PanelSettingsPage';
import { RoutingPage } from './pages/RoutingPage';
import { SquadsPage } from './pages/SquadsPage';
import { TopologyPage } from './pages/TopologyPage';
import { TrafficHistoryPage } from './pages/TrafficHistoryPage';
import { UsersPage } from './pages/UsersPage';
import { XrayConfigPage } from './pages/XrayConfigPage';

const COLLAPSED_KEY = 'orbita_sidebar_collapsed';
const SIDEBAR_WIDTH = 270;
const RAIL_WIDTH = 80;
/** Above the page, but below the dialogs and popups of Ant Design, which start at 1000. */
const SIDEBAR_Z_INDEX = 100;
/** Menu key of an action, unlike the others, which are pages. */
const LOGOUT_KEY = 'logout';
/** A bit longer than the animation with which a submenu opens. */
const MENU_ANIMATION_MS = 400;
const RELEASES_URL = 'https://github.com/NeciMNK/Orbita/releases';
/** The server searches for releases itself every few hours, so this only reads its result. */
const UPDATE_POLL_MS = 60_000;

interface Page {
  key: string;
  label: MessageKey;
  icon: ReactNode;
  component: ComponentType;
  /** Hidden from viewers, for whom the API would answer 403. */
  privileged?: boolean;
  /** Also works for admins who are limited to some nodes; the API refuses them the data of the others. */
  scoped?: boolean;
  /**
   * Settings on the page that the quick search offers. A section is either the ID of an element,
   * to which the shell scrolls, or a tab that the page opens itself.
   */
  settings?: { label: MessageKey; section: string }[];
  /** Makes the page a collapsible submenu with one item per section. */
  sections?: readonly NavSection[];
  /** Further names by which the quick search finds the page. */
  keywords?: readonly MessageKey[];
  /**
   * Where the page is offered besides the quick search: in the menu by default, as an item of the
   * submenu "Panel settings", in the footer, or nowhere, if another page links to it.
   */
  place?: 'settings' | 'footer' | 'search';
}

const PAGES: Page[] = [
  { key: 'dashboard', label: 'Dashboard', icon: <DashboardOutlined />, component: DashboardPage },
  { key: 'hosts', label: 'Hosts & Inbounds', icon: <GlobalOutlined />, component: HostsPage, scoped: true },
  { key: 'users', label: 'Users', icon: <UserOutlined />, component: UsersPage },
  { key: 'squads', label: 'Squads', icon: <TeamOutlined />, component: SquadsPage },
  {
    key: 'ledger',
    label: 'Ledger',
    icon: <WalletOutlined />,
    component: LedgerPage,
    settings: [
      { label: 'Free plan', section: 'free-plan' },
      { label: 'Plans', section: 'plans' },
      { label: 'Webhooks', section: 'webhooks' },
    ],
  },
  { key: 'traffic-history', label: 'Traffic History', icon: <BarChartOutlined />, component: TrafficHistoryPage },
  { key: 'nodes', label: 'Nodes', icon: <CloudServerOutlined />, component: NodesPage, scoped: true },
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
    key: 'settings',
    label: 'Panel settings',
    icon: <SettingOutlined />,
    component: PanelSettingsPage,
    sections: SETTINGS_SECTIONS,
  },
  {
    key: 'xray',
    label: 'Xray Config',
    icon: <FileTextOutlined />,
    component: XrayConfigPage,
    sections: XRAY_SECTIONS,
  },
  {
    key: 'cluster',
    label: 'Master panels',
    icon: <ClusterOutlined />,
    component: ClusterPage,
    keywords: ['Cluster & Backups'],
    place: 'settings',
  },
  {
    key: 'audit-logs',
    label: 'Audit Logs',
    icon: <AuditOutlined />,
    component: AuditLogsPage,
    privileged: true,
    place: 'search',
  },
  { key: 'api-docs', label: 'API Docs', icon: <ReadOutlined />, component: ApiDocsPage, place: 'footer', scoped: true },
];

// A constant, so that the pages keep their identity between renders.
const SCOPED_PAGES: Page[] = PAGES.flatMap((page) => {
  if (page.key === 'settings') return [{ ...page, sections: SCOPED_SETTINGS_SECTIONS }];
  return page.scoped ? [page] : [];
});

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

function LanguageSwitcher({ size }: { size?: 'small' }) {
  const { t, lang, setLang } = useI18n();
  return (
    <Segmented<Lang>
      size={size}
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

/** Version of the panel as a link to its releases, with a dot if there is a newer one. */
function VersionLink({ collapsed }: { collapsed: boolean }) {
  const { t } = useI18n();
  // Loaded once: another version can only run after a restart, which reloads the page. Without an
  // answer the link simply has no version; the dashboard reports such errors.
  const version = useApi(getSystemMetrics).data?.version;
  const update = useApi(getSystemUpdate, UPDATE_POLL_MS).data;
  const available = update?.update_available === true;
  const hint = available
    ? t('Update {version} is available', { version: update.latest_version })
    : t('Releases on GitHub');
  return (
    <Tooltip title={hint} placement="right">
      <Typography.Link
        href={RELEASES_URL}
        target="_blank"
        rel="noopener noreferrer"
        // Contains the hint, because the dot alone says nothing to screen readers.
        aria-label={[version, hint].filter(Boolean).join(', ')}
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          gap: 10,
          padding: '8px 12px 12px',
          color: 'rgba(255, 255, 255, 0.65)', // like the menu; the link blue is hard to read here
        }}
      >
        <Badge dot={available} status="warning">
          <GithubOutlined style={{ fontSize: 18 }} />
        </Badge>
        {!collapsed && <span>{version ?? 'GitHub'}</span>}
      </Typography.Link>
    </Tooltip>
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
  // Collapsed means not pinned: the page then only leaves room for the rail.
  const [collapsed, setCollapsed] = useState(storedCollapsed);
  /** Whether an unpinned sidebar is open for now, because of the pointer or the keyboard. */
  const [peeking, setPeeking] = useState(false);
  const expanded = !collapsed || peeking;
  // Delay showing the wordmark and header controls until the width transition finishes
  // so text never wraps or flickers while the sidebar opens.
  const [labelsVisible, setLabelsVisible] = useState(expanded);
  useEffect(() => {
    if (!expanded) {
      setLabelsVisible(false);
      return;
    }
    const timer = window.setTimeout(() => setLabelsVisible(true), 150);
    return () => window.clearTimeout(timer);
  }, [expanded]);
  const [searching, setSearching] = useState(false);
  const hash = useHash();
  const pages = (isScoped(session) ? SCOPED_PAGES : PAGES).filter((item) => !item.privileged || canWrite(session));
  const page = pages.find(({ key }) => hash.page === key) ?? pages[0];
  const PageComponent = page.component;
  const section = page.sections && findSection(page.sections, hash.section);
  // The keys of the menu are the targets of navigate(), so that a click needs no lookup.
  const selected = section ? `${page.key}/${section.key}` : page.key;
  // The submenu that contains the selected item, if any.
  const submenu = page.sections ? page.key : page.place === 'settings' ? 'settings' : undefined;
  const [openMenus, setOpenMenus] = useState<string[]>([]);
  const menuRef = useRef<HTMLElement>(null);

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
    if (page.sections) {
      // A section replaces the whole content, which would otherwise keep the scroll position.
      window.scrollTo(0, 0);
    } else if (hash.section) {
      document.getElementById(hash.section)?.scrollIntoView();
    }
  }, [page.sections, hash.page, hash.section]);

  useEffect(() => {
    // Also after a jump from the quick search. The admin may still close the submenu afterwards.
    if (submenu) setOpenMenus((open) => (open.includes(submenu) ? open : [...open, submenu]));
  }, [page, submenu]);

  useEffect(() => {
    // After a deep link or a quick search, the item may be below the visible part of the menu. Its
    // final position is only known once the submenu has opened.
    const timer = window.setTimeout(() => {
      menuRef.current?.querySelector('.ant-menu-item-selected')?.scrollIntoView({ block: 'nearest' });
    }, MENU_ANIMATION_MS);
    return () => window.clearTimeout(timer);
  }, [selected]);

  const toggleSidebar = () => {
    storeCollapsed(!collapsed);
    setCollapsed(!collapsed);
    // Close at once, although the pointer is still on the button. Entering again reopens it.
    setPeeking(false);
  };

  const paletteItems: PaletteItem[] = pages.flatMap(({ key, label, icon, settings = [], sections, keywords, place }) => [
    // A submenu is no page of its own; its name still finds all of its items.
    ...(sections ?? []).map((item) => ({
      target: `${key}/${item.key}`,
      label: item.label,
      parent: label,
      icon: item.icon,
      keywords: item.keywords,
    })),
    ...(sections
      ? []
      : [{ target: key, label, icon, keywords, parent: place === 'settings' ? ('Panel settings' as const) : undefined }]),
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

  // Pages with their own address, such as #cluster, that are listed below the sections of the settings.
  const settingsPages = pages
    .filter(({ place }) => place === 'settings')
    .map(({ key, label, icon }) => ({ key, label: t(label), icon }));

  const toggleLabel = collapsed ? t('Pin sidebar open') : t('Collapse sidebar');

  return (
    <Layout hasSider style={{ minHeight: '100vh' }}>
      {/* Reserves the space of the sidebar, which is fixed. Hovering changes only the sidebar. */}
      <div
        aria-hidden
        style={{ flex: 'none', width: collapsed ? RAIL_WIDTH : SIDEBAR_WIDTH, transition: 'width 0.2s' }}
      />
      <Layout.Sider
        width={SIDEBAR_WIDTH}
        collapsedWidth={RAIL_WIDTH}
        collapsed={!expanded}
        breakpoint="lg"
        // Not stored: a narrow window must not change the choice for wide ones.
        onBreakpoint={(narrow) => setCollapsed(narrow || storedCollapsed())}
        onMouseEnter={() => setPeeking(true)}
        onMouseLeave={() => setPeeking(false)}
        // The same for the keyboard. Focus from a click, or given back by the browser when its
        // window becomes active, must not open the sidebar.
        onFocus={(event) => {
          if (event.target.matches(':focus-visible')) setPeeking(true);
        }}
        onBlur={(event) => {
          // relatedTarget is null if the window lost the focus or the pointer hit empty space.
          if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget)) setPeeking(false);
        }}
        style={{
          position: 'fixed',
          insetBlock: 0,
          insetInlineStart: 0,
          height: '100vh',
          zIndex: SIDEBAR_Z_INDEX,
          boxShadow: collapsed && peeking ? '6px 0 24px rgba(0, 0, 0, 0.45)' : undefined,
        }}
      >
        {/* Only the menu scrolls, so that search and footer stay in reach on low screens. */}
        {/* The full labels are there before the animation ends, and must not stick out until then. */}
        <Flex vertical style={{ height: '100%', overflow: 'hidden' }}>
          <Flex
            align="center"
            justify={labelsVisible ? 'space-between' : 'center'}
            gap="small"
            style={{
              height: 64,
              flexShrink: 0,
              padding: labelsVisible ? '0 16px' : '0 8px',
              overflow: 'hidden',
              whiteSpace: 'nowrap',
            }}
          >
            <OrbitaLogo size={32} wordmark={labelsVisible} />
            {labelsVisible && <LanguageSwitcher size="small" />}
            {labelsVisible && (
              <Tooltip title={toggleLabel} placement="right">
                <Button
                  type="text"
                  icon={collapsed ? <RightOutlined /> : <LeftOutlined />}
                  aria-label={toggleLabel}
                  aria-expanded={expanded}
                  onClick={toggleSidebar}
                />
              </Tooltip>
            )}
          </Flex>
          <div style={{ padding: '0 12px 12px', flexShrink: 0 }}>
            <Button
              block
              icon={<SearchOutlined />}
              aria-label={t('Quick search')}
              aria-keyshortcuts="Control+K Meta+K"
              onClick={() => setSearching(true)}
            >
              {labelsVisible && (
                <Flex justify="space-between" style={{ flex: 1, whiteSpace: 'nowrap' }}>
                  <span>{t('Search...')}</span>
                  <Typography.Text type="secondary">Ctrl+K</Typography.Text>
                </Flex>
              )}
            </Button>
          </div>
          <nav
            ref={menuRef}
            aria-label={t('Main menu')}
            style={{
              flex: 1,
              minHeight: 0,
              overflowY: 'auto',
              scrollbarWidth: 'thin',
              scrollbarColor: 'rgba(255, 255, 255, 0.25) transparent',
            }}
          >
            <Menu
              theme="dark"
              mode="inline"
              selectedKeys={[selected]}
              // The rail shows no submenus: using it opens the sidebar. The menu reports that they
              // close when it collapses; ignoring that keeps them open for the next time.
              openKeys={expanded ? openMenus : []}
              onOpenChange={(keys) => {
                if (expanded) setOpenMenus(keys);
              }}
              items={pages
                .filter(({ place }) => place === undefined)
                .map(({ key, label, icon, sections }) => ({
                  key,
                  label: t(label),
                  icon,
                  children: sections && [
                    ...sections.map((item) => ({
                      key: `${key}/${item.key}`,
                      label: t(item.label),
                      icon: item.icon,
                    })),
                    ...(key === 'settings' ? settingsPages : []),
                  ],
                }))}
              onClick={({ key }) => navigate(key)}
            />
          </nav>
          <div style={{ borderTop: '1px solid rgba(255, 255, 255, 0.12)' }}>
            <Menu
              theme="dark"
              mode="inline"
              selectedKeys={[selected]}
              items={[
                ...pages
                  .filter(({ place }) => place === 'footer')
                  .map(({ key, label, icon }) => ({ key, label: t(label), icon })),
                { key: LOGOUT_KEY, label: t('Log out'), icon: <LogoutOutlined />, disabled: loggingOut },
              ]}
              onClick={({ key }) => {
                if (key === LOGOUT_KEY) void handleLogout();
                else navigate(key);
              }}
            />
            <VersionLink collapsed={!labelsVisible} />
          </div>
        </Flex>
      </Layout.Sider>
      <Layout.Content style={{ padding: 24, minWidth: 0 }}>
        <Flex wrap align="center" justify="space-between" gap="small" style={{ marginBottom: 16 }}>
          <Typography.Title level={3} style={{ margin: 0 }}>
            {section ? `${t(page.label)}: ${t(section.label)}` : t(page.label)}
          </Typography.Title>
          <Flex align="center" gap="small">
            <Typography.Text>{session.username}</Typography.Text>
            <Tag>{tx(session.role)}</Tag>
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
