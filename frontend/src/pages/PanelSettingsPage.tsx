// Settings of the panel, one section per item of the submenu "Panel settings".
//
// Data flow: the hash "#settings/<section>" selects the section, and each card loads its own data
// when it is shown. The page only arranges the cards; a setting that also appears elsewhere uses the
// same component there. The API enforces the permissions.
import { Button, Flex } from 'antd';
import type { ComponentType } from 'react';
import { getSubSettings, listPlans, listSpeedTiers } from '../api/client';
import { AccountCard } from '../components/AccountCard';
import { AlertRoutingCard } from '../components/AlertRoutingCard';
import { BackupsCard } from '../components/BackupsCard';
import { BalancersOverview } from '../components/BalancersOverview';
import { DNSProvisioningCard } from '../components/DNSProvisioningCard';
import { DecoySiteCard } from '../components/DecoySiteCard';
import { EdgeProxyCard } from '../components/EdgeProxyCard';
import { FreePlanCard } from '../components/FreePlanCard';
import { ImportMigrationCard } from '../components/ImportMigrationCard';
import { LoadError } from '../components/LoadError';
import { PanelProxyCard } from '../components/PanelProxyCard';
import { SecretPathsCard } from '../components/SecretPathsCard';
import { SplitTunnelingCard } from '../components/SplitTunnelingCard';
import { SubFormatsCard } from '../components/SubFormatsCard';
import { SubSettingsCard } from '../components/SubSettingsCard';
import { TelegramBotCard } from '../components/TelegramBotCard';
import { UpdatesCard } from '../components/UpdatesCard';
import { WebhooksCard } from '../components/WebhooksCard';
import { useApi } from '../hooks/useApi';
import { navigate, useHash } from '../hooks/useHash';
import { canWrite, isOwner, isScoped, useSession } from '../hooks/useSession';
import { useI18n } from '../i18n';
import { SCOPED_SETTINGS_SECTIONS, SETTINGS_SECTIONS, findSection } from '../navigation';
import type { SettingsSection } from '../navigation';
import { CertificatesPage } from './CertificatesPage';

function PanelSection() {
  const owner = isOwner(useSession());
  return (
    <Flex vertical gap="middle">
      <UpdatesCard />
      {/* The API hides the paths from everybody else. */}
      {owner && <SecretPathsCard />}
      <PanelProxyCard />
      <EdgeProxyCard />
      <DecoySiteCard />
      <DNSProvisioningCard />
    </Flex>
  );
}

function BackupsSection() {
  const { t } = useI18n();
  return (
    <Flex vertical gap="middle">
      <BackupsCard />
      <div>
        <Button onClick={() => navigate('cluster')}>{t('Masters of the cluster')}</Button>
      </div>
    </Flex>
  );
}

function NotificationsSection() {
  const writable = canWrite(useSession());
  return (
    <Flex vertical gap="middle">
      {/* The API hides webhooks from viewers, because their URLs may contain tokens. */}
      {writable && <WebhooksCard />}
      <AlertRoutingCard />
    </Flex>
  );
}

function SubscriptionSection() {
  const { t } = useI18n();
  const plans = useApi(listPlans);
  const tiers = useApi(listSpeedTiers);
  return (
    <Flex vertical gap="middle">
      <SubSettingsCard settings={useApi(getSubSettings)} />
      <LoadError what={t('plans')} error={plans.error} onRetry={plans.reload} />
      <LoadError what={t('speed tiers')} error={tiers.error} onRetry={tiers.reload} />
      <FreePlanCard plans={plans} tiers={tiers.data ?? []} />
    </Flex>
  );
}

function FormatsSection() {
  return (
    <Flex vertical gap="middle">
      <SplitTunnelingCard />
      <SubFormatsCard />
    </Flex>
  );
}

const CONTENT: Record<SettingsSection, ComponentType> = {
  panel: PanelSection,
  account: AccountCard,
  certificates: CertificatesPage,
  backups: BackupsSection,
  telegram: TelegramBotCard,
  notifications: NotificationsSection,
  subscription: SubscriptionSection,
  formats: FormatsSection,
  balancers: BalancersOverview,
  import: ImportMigrationCard,
};

/** Shows the section named in the URL. */
export function PanelSettingsPage() {
  const sections = isScoped(useSession()) ? SCOPED_SETTINGS_SECTIONS : SETTINGS_SECTIONS;
  const Content = CONTENT[findSection<SettingsSection>(sections, useHash().section).key];
  return <Content />;
}
