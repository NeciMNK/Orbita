import { ApiOutlined, DashboardOutlined, LinkOutlined, TeamOutlined } from '@ant-design/icons';
import { App as AntApp, ConfigProvider, Layout, Menu, Typography, theme } from 'antd';
import { useSyncExternalStore } from 'react';
import type { ComponentType, ReactNode } from 'react';
import { DashboardPage } from './pages/DashboardPage';
import { ProtocolsPage } from './pages/ProtocolsPage';
import { SubscriptionsPage } from './pages/SubscriptionsPage';
import { UsersPage } from './pages/UsersPage';

interface Page {
  key: string;
  label: string;
  icon: ReactNode;
  component: ComponentType;
}

const PAGES: Page[] = [
  { key: 'dashboard', label: 'Dashboard', icon: <DashboardOutlined />, component: DashboardPage },
  { key: 'users', label: 'Users', icon: <TeamOutlined />, component: UsersPage },
  { key: 'protocols', label: 'Protocols', icon: <ApiOutlined />, component: ProtocolsPage },
  {
    key: 'subscriptions',
    label: 'Subscriptions',
    icon: <LinkOutlined />,
    component: SubscriptionsPage,
  },
];

function subscribeToHash(onChange: () => void) {
  window.addEventListener('hashchange', onChange);
  return () => window.removeEventListener('hashchange', onChange);
}

function readHash() {
  return window.location.hash;
}

export function App() {
  // The page lives in the URL hash, so reload and the back button work.
  const hash = useSyncExternalStore(subscribeToHash, readHash);
  const page = PAGES.find(({ key }) => hash === `#${key}`) ?? PAGES[0];
  const PageComponent = page.component;

  return (
    <ConfigProvider theme={{ algorithm: theme.darkAlgorithm }}>
      <AntApp>
        <Layout style={{ minHeight: '100vh' }}>
          <Layout.Sider breakpoint="lg" collapsible>
            <Typography.Title level={4} ellipsis style={{ margin: 0, padding: 16 }}>
              Stratum
            </Typography.Title>
            <Menu
              theme="dark"
              mode="inline"
              selectedKeys={[page.key]}
              items={PAGES.map(({ key, label, icon }) => ({ key, label, icon }))}
              onClick={({ key }) => {
                window.location.hash = key;
              }}
            />
          </Layout.Sider>
          <Layout.Content style={{ padding: 24, minWidth: 0 }}>
            <Typography.Title level={3} style={{ marginTop: 0 }}>
              {page.label}
            </Typography.Title>
            <PageComponent />
          </Layout.Content>
        </Layout>
      </AntApp>
    </ConfigProvider>
  );
}
