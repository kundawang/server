import React from 'react';
import {Link} from 'react-router';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Checkbox from '@mui/material/Checkbox';
import Chip from '@mui/material/Chip';
import FormControlLabel from '@mui/material/FormControlLabel';
import Paper from '@mui/material/Paper';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import Delete from '@mui/icons-material/Delete';
import Refresh from '@mui/icons-material/Refresh';
import Info from '@mui/icons-material/Info';
import Security from '@mui/icons-material/Security';
import Check from '@mui/icons-material/Check';
import DefaultPage from '../common/DefaultPage';
import LoadingSpinner from '../common/LoadingSpinner';
import {useStores} from '../stores';
import {
    IPluginResetPreview,
    IPluginResetResult,
    IPluginResetRules,
    IPluginResetTarget,
} from '../types';

const formatBytes = (bytes: number): string => {
    if (bytes === 0) {
        return '0 B';
    }
    const units = ['B', 'KiB', 'MiB', 'GiB'];
    const exponent = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
    const value = bytes / Math.pow(1024, exponent);
    return `${value.toFixed(exponent === 0 ? 0 : 1)} ${units[exponent]}`;
};

const errorDescription = (error: unknown): string => {
    const maybe = error as {
        response?: {data?: {errorDescription?: string; error?: string}};
        message?: string;
    };
    return (
        maybe?.response?.data?.errorDescription ||
        maybe?.response?.data?.error ||
        maybe?.message ||
        'Request failed'
    );
};

const ruleLabels: Array<{key: keyof IPluginResetRules; label: string}> = [
    {
        key: 'deletePluginConfig',
        label: 'The plugin configuration (including its YAML config and webhook token) is deleted.',
    },
    {
        key: 'deletePluginStorage',
        label: 'The plugin storage blob is deleted together with the configuration.',
    },
    {
        key: 'deleteInternalApplication',
        label: 'The auto generated internal application linked to the plugin is deleted.',
    },
    {
        key: 'deleteApplicationMessages',
        label: 'All historical messages of that internal application are deleted in the same transaction.',
    },
    {
        key: 'otherPluginsUntouched',
        label: 'Configurations, instances and data of every other plugin are left untouched.',
    },
    {
        key: 'otherApplicationsUntouched',
        label: 'Applications not linked to the reset plugin are left untouched.',
    },
    {
        key: 'otherMessagesUntouched',
        label: 'Messages of applications not linked to the reset plugin are left untouched.',
    },
    {
        key: 'freshReinstall',
        label: 'A same-name reinstall creates a fresh config, token, storage and application and cannot read the old secrets.',
    },
];

const PluginResetView = () => {
    const {pluginStore} = useStores();
    const [modulePath, setModulePath] = React.useState('');
    const [preview, setPreview] = React.useState<IPluginResetPreview | null>(null);
    const [previewLoading, setPreviewLoading] = React.useState(false);
    const [previewError, setPreviewError] = React.useState<string | null>(null);
    const [confirmed, setConfirmed] = React.useState(false);
    const [submitting, setSubmitting] = React.useState(false);
    const [submitError, setSubmitError] = React.useState<string | null>(null);
    const [result, setResult] = React.useState<IPluginResetResult | null>(null);

    const trimmedPath = modulePath.trim();
    const pathChanged = preview !== null && preview.modulePath !== trimmedPath;

    const loadPreview = async () => {
        if (!trimmedPath || previewLoading) {
            return;
        }
        setPreviewLoading(true);
        setPreviewError(null);
        setPreview(null);
        setResult(null);
        setConfirmed(false);
        setSubmitError(null);
        try {
            setPreview(await pluginStore.requestResetPreview(trimmedPath));
        } catch (error) {
            setPreviewError(errorDescription(error));
        } finally {
            setPreviewLoading(false);
        }
    };

    const performReset = async () => {
        if (!preview || !confirmed || submitting || pathChanged) {
            return;
        }
        setSubmitting(true);
        setSubmitError(null);
        try {
            setResult(await pluginStore.resetPlugin(preview.modulePath));
            setPreview(null);
            setConfirmed(false);
        } catch (error) {
            setSubmitError(errorDescription(error));
        } finally {
            setSubmitting(false);
        }
    };

    const startOver = () => {
        setModulePath('');
        setPreview(null);
        setPreviewError(null);
        setConfirmed(false);
        setSubmitError(null);
        setResult(null);
    };

    return (
        <DefaultPage
            title="Reset Plugin Configuration"
            maxWidth={1100}
            rightControl={
                <Link to="/plugins" className="plugin-reset-back-link">
                    <Button startIcon={<Refresh />}>Back to plugins</Button>
                </Link>
            }>
            <GridContainer>
                <Paper elevation={6} className="plugin-reset-intro" sx={{p: 2, width: '100%'}}>
                    <Typography variant="body2" color="text.secondary">
                        When a plugin file was removed but its database configuration and internal
                        application remain, or before reinstalling a plugin with the same module
                        path, inspect the affected data here and reset it explicitly. Only the owner
                        of a configuration or an administrator can perform the reset. The preview
                        never shows stored secrets or tokens.
                    </Typography>
                </Paper>

                <Paper elevation={6} className="plugin-reset-form" sx={{p: 2, width: '100%'}}>
                    <Box
                        sx={{
                            display: 'flex',
                            gap: 2,
                            flexWrap: 'wrap',
                            alignItems: 'flex-start',
                        }}>
                        <TextField
                            label="Plugin module path"
                            value={modulePath}
                            onChange={(event) => {
                                setModulePath(event.target.value);
                                setResult(null);
                            }}
                            onKeyDown={(event) => {
                                if (event.key === 'Enter') {
                                    void loadPreview();
                                }
                            }}
                            placeholder="github.com/example/plugin"
                            fullWidth
                            required
                            disabled={previewLoading || submitting}
                            className="reset-module-path-input"
                            helperText="The stable module path reported by the plugin (the same identifier used in /plugins details)."
                        />
                        <Button
                            variant="contained"
                            onClick={() => void loadPreview()}
                            disabled={!trimmedPath || previewLoading || submitting}
                            className="reset-preview-button"
                            sx={{mt: 1}}>
                            {previewLoading ? 'Loading…' : 'Preview impact'}
                        </Button>
                    </Box>
                    {previewError ? (
                        <Alert severity="error" sx={{mt: 2}} className="reset-preview-error">
                            {previewError}
                        </Alert>
                    ) : null}
                </Paper>

                {previewLoading ? <LoadingSpinner /> : null}

                {preview ? <PreviewPanel preview={preview} pathChanged={pathChanged} /> : null}

                {preview && !pathChanged ? (
                    <Paper
                        elevation={6}
                        className="plugin-reset-confirm"
                        sx={{p: 2, width: '100%'}}>
                        <Typography variant="h6" gutterBottom>
                            Explicit confirmation
                        </Typography>
                        <FormControlLabel
                            control={
                                <Checkbox
                                    checked={confirmed}
                                    onChange={(event) => setConfirmed(event.target.checked)}
                                    className="reset-confirm-checkbox"
                                    disabled={submitting}
                                    color="error"
                                />
                            }
                            label="I have reviewed the affected configurations and applications. I understand the reset permanently deletes the plugin configuration (including secrets and token), its storage, its internal application and all of that application's historical messages. Other plugins, applications and messages are not affected."
                        />
                        {submitError ? (
                            <Alert severity="error" sx={{mt: 1}} className="reset-submit-error">
                                {submitError}
                            </Alert>
                        ) : null}
                        <Box sx={{display: 'flex', gap: 2, alignItems: 'center', mt: 1}}>
                            <Button
                                variant="contained"
                                color="error"
                                startIcon={<Delete />}
                                onClick={() => void performReset()}
                                disabled={!confirmed || submitting}
                                className="reset-submit-button">
                                {submitting ? 'Resetting…' : 'Reset plugin configuration'}
                            </Button>
                            <Typography variant="body2" color="text.secondary">
                                The same identity that loaded the preview performs the cleanup; the
                                server re-checks authorization and the affected set at submit time.
                            </Typography>
                        </Box>
                    </Paper>
                ) : null}

                {result ? <ResultPanel result={result} onStartOver={startOver} /> : null}
            </GridContainer>
        </DefaultPage>
    );
};

const GridContainer: React.FC<React.PropsWithChildren> = ({children}) => (
    <div style={{display: 'flex', flexDirection: 'column', gap: 16, width: '100%'}}>{children}</div>
);

const PreviewPanel: React.FC<{preview: IPluginResetPreview; pathChanged: boolean}> = ({
    preview,
    pathChanged,
}) => (
    <Paper elevation={6} className="plugin-reset-preview" sx={{p: 2, width: '100%'}}>
        <Box
            sx={{display: 'flex', gap: 1, flexWrap: 'wrap', alignItems: 'center', mb: 2}}
            className="reset-preview-header">
            <Typography variant="h6" className="reset-preview-title">
                Impact for {preview.pluginName}
            </Typography>
            <Chip
                size="small"
                color={preview.loaded ? 'success' : 'error'}
                label={preview.loaded ? 'Plugin loaded' : 'Plugin file not loaded'}
                className="reset-loaded-chip"
            />
            <Chip
                size="small"
                color={preview.scope === 'admin' ? 'warning' : 'default'}
                icon={<Security />}
                label={
                    preview.scope === 'admin'
                        ? 'Administrator scope (all users)'
                        : 'Owner scope (your configurations)'
                }
                className="reset-scope-chip"
            />
        </Box>

        <Box sx={{display: 'flex', gap: 2, flexWrap: 'wrap', mb: 2}}>
            <Stat label="Configurations" value={String(preview.totalConfs)} />
            <Stat label="Internal applications" value={String(preview.totalApplications)} />
            <Stat label="Historical messages" value={String(preview.totalMessages)} />
            <Stat label="Config size" value={formatBytes(preview.totalConfigBytes)} />
            <Stat label="Storage size" value={formatBytes(preview.totalStorageBytes)} />
        </Box>

        {pathChanged ? (
            <Alert severity="warning" sx={{mb: 2}}>
                The module path was changed after the preview. Press “Preview impact” again before
                confirming.
            </Alert>
        ) : null}

        <Table size="small" className="reset-target-table">
            <TableHead>
                <TableRow>
                    <TableCell>Conf ID</TableCell>
                    <TableCell>Owner</TableCell>
                    <TableCell>Runtime state</TableCell>
                    <TableCell>Config</TableCell>
                    <TableCell>Storage</TableCell>
                    <TableCell>Linked application</TableCell>
                </TableRow>
            </TableHead>
            <TableBody>
                {preview.targets.map((target) => (
                    <TargetRow key={target.pluginConfId} target={target} />
                ))}
            </TableBody>
        </Table>

        <Typography variant="subtitle2" sx={{mt: 2, mb: 1}}>
            Cleanup rules
        </Typography>
        <Box component="ul" sx={{m: 0, pl: 2}} className="reset-rules">
            {ruleLabels.map((rule) => (
                <li key={rule.key}>
                    <Box sx={{display: 'flex', gap: 1, alignItems: 'flex-start'}}>
                        <Check
                            fontSize="small"
                            color={preview.rules[rule.key] ? 'success' : 'disabled'}
                        />
                        <Typography variant="body2">{rule.label}</Typography>
                    </Box>
                </li>
            ))}
        </Box>

        <Alert severity="info" icon={<Info />} sx={{mt: 2}}>
            Running instances are disabled safely before deletion. The configuration, its linked
            application and the application's messages are removed in one database transaction; a
            failure rolls everything back and restores the running plugin, so a half-deleted state
            cannot occur.
        </Alert>
    </Paper>
);

const Stat: React.FC<{label: string; value: string}> = ({label, value}) => (
    <Paper variant="outlined" sx={{px: 2, py: 1, minWidth: 130}} className="reset-stat">
        <Typography variant="h6" component="div">
            {value}
        </Typography>
        <Typography variant="caption" color="text.secondary">
            {label}
        </Typography>
    </Paper>
);

const TargetRow: React.FC<{target: IPluginResetTarget}> = ({target}) => {
    const state = target.running ? (
        <Chip size="small" color="success" label="Running" className="reset-target-running" />
    ) : target.instanceLoaded ? (
        <Chip size="small" variant="outlined" label="Loaded, disabled" />
    ) : (
        <Chip size="small" color="warning" variant="outlined" label="Not loaded (file missing)" />
    );
    return (
        <TableRow className="reset-target-row">
            <TableCell>{target.pluginConfId}</TableCell>
            <TableCell>
                {target.userName ? `${target.userName} (#${target.userId})` : `#${target.userId}`}
            </TableCell>
            <TableCell>{state}</TableCell>
            <TableCell>{target.hasConfig ? `${formatBytes(target.configBytes)}` : '—'}</TableCell>
            <TableCell>{target.hasStorage ? formatBytes(target.storageBytes) : '—'}</TableCell>
            <TableCell>
                {target.application ? (
                    <span className="reset-target-app">
                        #{target.application.id} {target.application.name}
                        <br />
                        <Typography variant="caption" color="text.secondary">
                            {target.application.messageCount} historical message(s)
                        </Typography>
                    </span>
                ) : (
                    '—'
                )}
            </TableCell>
        </TableRow>
    );
};

const ResultPanel: React.FC<{result: IPluginResetResult; onStartOver: () => void}> = ({
    result,
    onStartOver,
}) => (
    <Paper elevation={6} className="plugin-reset-result" sx={{p: 2, width: '100%'}}>
        <Alert severity={result.verified ? 'success' : 'warning'} className="reset-result-alert">
            <Typography variant="h6" component="div">
                Reset{' '}
                {result.verified ? 'completed and verified' : 'committed (verification pending)'}
            </Typography>
            <Typography variant="body2">
                Module path <code>{result.modulePath}</code> in {result.scope} scope: deleted{' '}
                {result.deletedConfs} configuration(s), {result.deletedApplications} application(s),{' '}
                {result.deletedMessages} historical message(s); stopped {result.stoppedInstances}{' '}
                live instance(s).
            </Typography>
        </Alert>
        <Table size="small" sx={{mt: 2}} className="reset-result-table">
            <TableHead>
                <TableRow>
                    <TableCell>Conf ID</TableCell>
                    <TableCell>Owner</TableCell>
                    <TableCell>Application deleted</TableCell>
                    <TableCell>Messages deleted</TableCell>
                    <TableCell>Instance stopped</TableCell>
                </TableRow>
            </TableHead>
            <TableBody>
                {result.targets.map((target) => (
                    <TableRow key={target.pluginConfId}>
                        <TableCell>{target.pluginConfId}</TableCell>
                        <TableCell>#{target.userId}</TableCell>
                        <TableCell>{target.applicationDeleted ? 'yes' : 'none'}</TableCell>
                        <TableCell>{target.deletedMessages}</TableCell>
                        <TableCell>{target.instanceStopped ? 'yes' : 'no live instance'}</TableCell>
                    </TableRow>
                ))}
            </TableBody>
        </Table>
        <Box sx={{mt: 2}}>
            <Button variant="outlined" onClick={onStartOver} className="reset-another-button">
                Reset another plugin
            </Button>
        </Box>
    </Paper>
);

export default PluginResetView;
