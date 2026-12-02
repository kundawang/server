export interface IApplication {
    id: number;
    token: string;
    name: string;
    sortKey: string;
    description: string;
    image: string;
    internal: boolean;
    defaultPriority: number;
    lastUsed: string | null;
    createdAt: string;
}

export interface IClient {
    id: number;
    token: string;
    name: string;
    lastUsed: string | null;
    elevatedUntil?: string;
    createdAt: string;
    expiresAfterInactivitySeconds: number;
    expiresAt: string | null;
}

export interface IPlugin {
    id: number;
    token: string;
    name: string;
    modulePath: string;
    enabled: boolean;
    author?: string;
    website?: string;
    license?: string;
    capabilities: Array<'webhooker' | 'displayer' | 'configurer' | 'messenger' | 'storager'>;
    createdAt: string;
}

export interface IMessage {
    id: number;
    appid: number;
    message: string;
    title: string;
    priority: number;
    date: string;
    image?: string;
    extras?: IMessageExtras;
}

export interface IMessageExtras {
    [key: string]: any; // eslint-disable-line  @typescript-eslint/no-explicit-any
}

export interface IPagedMessages {
    paging: IPaging;
    messages: IMessage[];
}

export interface IPaging {
    next?: string;
    since?: number;
    size: number;
    limit: number;
}

export interface IUser {
    id: number;
    name: string;
    admin: boolean;
    createdAt: string;
}

export interface ICurrentUser extends IUser {
    clientId?: number;
    elevatedUntil?: string;
}

export interface IVersion {
    version: string;
    commit: string;
    buildDate: string;
}

export interface IPluginResetApplication {
    id: number;
    name: string;
    internal: boolean;
    messageCount: number;
    image?: string;
}

export interface IPluginResetTarget {
    pluginConfId: number;
    userId: number;
    userName?: string;
    modulePath: string;
    enabled: boolean;
    instanceLoaded: boolean;
    running: boolean;
    hasConfig: boolean;
    configBytes: number;
    hasStorage: boolean;
    storageBytes: number;
    application?: IPluginResetApplication;
}

export interface IPluginResetRules {
    deletePluginConfig: boolean;
    deletePluginStorage: boolean;
    deleteInternalApplication: boolean;
    deleteApplicationMessages: boolean;
    otherPluginsUntouched: boolean;
    otherApplicationsUntouched: boolean;
    otherMessagesUntouched: boolean;
    freshReinstall: boolean;
}

export interface IPluginResetPreview {
    modulePath: string;
    pluginName: string;
    loaded: boolean;
    scope: 'owner' | 'admin';
    callerUserId: number;
    totalConfs: number;
    totalApplications: number;
    totalMessages: number;
    totalConfigBytes: number;
    totalStorageBytes: number;
    targets: IPluginResetTarget[];
    rules: IPluginResetRules;
}

export interface IPluginResetTargetResult {
    pluginConfId: number;
    userId: number;
    applicationId: number;
    applicationDeleted: boolean;
    deletedMessages: number;
    instanceStopped: boolean;
}

export interface IPluginResetResult {
    modulePath: string;
    scope: 'owner' | 'admin';
    deletedConfs: number;
    deletedApplications: number;
    deletedMessages: number;
    stoppedInstances: number;
    targets: IPluginResetTargetResult[];
    verified: boolean;
}
