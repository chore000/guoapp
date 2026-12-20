import 'dart:convert';
import 'dart:io';

import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:path_provider/path_provider.dart';

import 'core_bridge.dart';
import 'app_theme.dart';
import 'app_layout.dart';
import 'video_enhancement_preferences.dart';
import 'background_downloads.dart';
import 'local_store.dart';
import 'profiles_screen.dart';
import 'remote_widgets.dart';
import 'sources_screen.dart';
import 'widgets.dart';
import 'resource_settings_screen.dart';
import 'lan_screen.dart';
import 'remote_download_screen.dart';
import 'web_server_screen.dart';

String storageSize(int bytes) {
  if (bytes < 0) return '暂不可用';
  if (bytes < 1024 * 1024) return '${(bytes / 1024).toStringAsFixed(1)} KB';
  if (bytes < 1024 * 1024 * 1024) {
    return '${(bytes / (1024 * 1024)).toStringAsFixed(1)} MB';
  }
  return '${(bytes / (1024 * 1024 * 1024)).toStringAsFixed(2)} GB';
}

class SettingsScreen extends StatefulWidget {
  const SettingsScreen({
    super.key,
    required this.repository,
    required this.store,
  });
  final AppRepository repository;
  final LocalStore store;
  @override
  State<SettingsScreen> createState() => _SettingsScreenState();
}

class _SettingsScreenState extends State<SettingsScreen> {
  final _listKey = GlobalKey<RemoteListState>();
  bool _busy = false;
  bool _tokenBusy = false;
  bool _taoguoConfigured = false;
  String _taoguoHint = '未配置：详情与分集需要抖音授权令牌';
  String? _message;

  @override
  void initState() {
    super.initState();
    _loadTaoguoToken();
  }

  Future<void> _loadTaoguoToken() async {
    if (!widget.repository.supportsSourceManagement) return;
    try {
      final status = await widget.repository.sourceToken('taoguo');
      if (!mounted) return;
      setState(() {
        _taoguoConfigured = status['configured'] == true;
        _taoguoHint = _taoguoTokenLabel(status);
      });
    } catch (_) {}
  }

  String _taoguoTokenLabel(Map<String, dynamic> status) {
    if (status['configured'] != true) {
      return '未配置：详情与分集需要抖音授权令牌';
    }
    if (status['hasAccessToken'] == true) return '已配置访问令牌';
    if (status['hasRefreshToken'] == true) return '已配置刷新令牌，使用时自动续期';
    return '已配置授权码，首次使用时自动换取令牌';
  }

  Future<void> _editTaoguoToken() async {
    final controller = TextEditingController();
    String? action;
    try {
      action = await showDialog<String>(
        context: context,
        builder: (context) => AlertDialog(
          title: const Text('桃果令牌'),
          content: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(_taoguoHint, style: Theme.of(context).textTheme.bodySmall),
              const SizedBox(height: 12),
              TextField(
                controller: controller,
                minLines: 3,
                maxLines: 6,
                decoration: const InputDecoration(
                  labelText: '粘贴 accessToken / refreshToken / 授权码',
                  hintText: '也可直接粘贴抖音返回的 JSON',
                  border: OutlineInputBorder(),
                ),
              ),
            ],
          ),
          actions: [
            if (_taoguoConfigured)
              TextButton(
                onPressed: () => Navigator.pop(context, 'clear'),
                child: const Text('清除'),
              ),
            TextButton(
              onPressed: () => Navigator.pop(context),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () => Navigator.pop(context, controller.text),
              child: const Text('保存'),
            ),
          ],
        ),
      );
    } finally {
      controller.dispose();
    }
    if (action == null || !mounted) return;
    setState(() => _tokenBusy = true);
    try {
      final status = action == 'clear'
          ? await widget.repository.sourceToken('taoguo', clear: true)
          : await widget.repository.sourceToken('taoguo', token: action);
      if (!mounted) return;
      setState(() {
        _taoguoConfigured = status['configured'] == true;
        _taoguoHint = _taoguoTokenLabel(status);
        _message = action == 'clear' ? '桃果令牌已清除' : '桃果令牌已保存';
      });
    } catch (error) {
      if (mounted) setState(() => _message = error.toString());
    } finally {
      if (mounted) setState(() => _tokenBusy = false);
    }
  }

  Future<void> _chooseTheme() async {
    if (AppLayout.isTelevision(context)) {
      final selected = await showDialog<String>(
        context: context,
        builder: (_) => TelevisionActionDialog(
          title: '外观主题',
          options: [
            for (final mode in ['light', 'dark', 'system'])
              TelevisionAction(
                value: mode,
                label: AppTheme.label(mode),
                description: mode == 'system' ? '随设备的深色模式自动切换' : null,
                icon: Icons.brightness_6_rounded,
              ),
          ],
        ),
      );
      if (selected != null && mounted) {
        await saveUserChange(
          context,
          () => widget.store.setThemeMode(selected),
        );
      }
      return;
    }
    final selected = await showDialog<String>(
      context: context,
      builder: (context) => SimpleDialog(
        title: const Text('外观主题'),
        children: [
          RadioGroup<String>(
            groupValue: widget.store.themeMode,
            onChanged: (value) => Navigator.pop(context, value),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                for (final mode in ['light', 'dark', 'system'])
                  RadioListTile<String>(
                    value: mode,
                    title: Text(AppTheme.label(mode)),
                    subtitle: mode == 'system'
                        ? const Text('随设备的深色模式自动切换')
                        : null,
                  ),
              ],
            ),
          ),
        ],
      ),
    );
    if (selected != null && mounted) {
      await saveUserChange(context, () => widget.store.setThemeMode(selected));
    }
  }

  Future<void> _chooseEnhancement() async {
    final preferences = widget.store.playbackPreferences;
    final current = preferences.enhancement;
    final selected = await showDialog<VideoEnhancementMode>(
      context: context,
      builder: (context) => SimpleDialog(
        title: const Text('画质增强'),
        children: [
          RadioGroup<VideoEnhancementMode>(
            groupValue: current.mode,
            onChanged: (value) => Navigator.pop(context, value),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                for (final mode in VideoEnhancementMode.values)
                  RadioListTile<VideoEnhancementMode>(
                    value: mode,
                    title: Text(mode.label),
                    subtitle: mode == VideoEnhancementMode.off
                        ? null
                        : const Text('播放时按需实时放大，耗电与占用会上升'),
                  ),
              ],
            ),
          ),
        ],
      ),
    );
    if (selected == null || !mounted) return;
    await saveUserChange(
      context,
      () => widget.store.setPlaybackPreferences(
        preferences.copyWith(enhancement: current.copyWith(mode: selected)),
      ),
    );
  }

  Future<void> _backup(bool restore) async {
    setState(() {
      _busy = true;
      _message = null;
    });
    try {
      if (!restore) {
        final content = await widget.store.exportBackup();
        final saved = await FilePicker.saveFile(
          fileName:
              '$appSlug-backup-${DateTime.now().toIso8601String().substring(0, 10)}.json',
          bytes: Uint8List.fromList(utf8.encode(content)),
          mimeType: 'application/json',
        );
        if (saved != null && mounted) setState(() => _message = '备份已保存');
      } else {
        final file = await FilePicker.pickFile(
          type: FileType.custom,
          allowedExtensions: ['json'],
        );
        if (file == null || !mounted) return;
        final size = await file.length();
        if (size == null || size > 8 * 1024 * 1024) {
          throw const FormatException('备份文件过大或无法读取');
        }
        final content = utf8.decode(await file.readAsBytes());
        final data = widget.store.validateBackup(content);
        if (!mounted) return;
        final summary =
            '包含 ${(data['profiles'] as List).length} 个用户。将替换本机的用户、追剧、观看记录和偏好设置；已下载视频保留。恢复后使用备份内的管理员密码登录。';
        final bool accepted;
        if (AppLayout.isTelevision(context)) {
          accepted =
              await showDialog<String>(
                context: context,
                builder: (_) => TelevisionActionDialog(
                  title: '恢复备份？',
                  options: [
                    TelevisionAction(
                      value: 'restore',
                      label: '恢复这套备份',
                      description: summary,
                      icon: Icons.restore_rounded,
                    ),
                  ],
                ),
              ) ==
              'restore';
        } else {
          accepted =
              await showDialog<bool>(
                context: context,
                builder: (context) => AlertDialog(
                  title: const Text('恢复备份？'),
                  content: Text(summary),
                  actions: [
                    TextButton(
                      onPressed: () => Navigator.pop(context, false),
                      child: const Text('取消'),
                    ),
                    FilledButton(
                      onPressed: () => Navigator.pop(context, true),
                      child: const Text('恢复'),
                    ),
                  ],
                ),
              ) ??
              false;
        }
        if (!accepted || !mounted) return;
        await widget.store.importBackup(content);
        if (mounted) Navigator.of(context).popUntil((route) => route.isFirst);
      }
    } catch (error) {
      if (mounted) setState(() => _message = error.toString());
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _toggleAutoExport() async {
    try {
      if (!widget.store.autoExport) {
        await BackgroundDownloads.ensureStarted();
      }
      await widget.store.setAutoExport(!widget.store.autoExport);
    } catch (error) {
      if (mounted) setState(() => _message = error.toString());
    }
  }

  Future<void> _toggleExportPosters() => saveUserChange(
    context,
    () => widget.store.setExportPosters(!widget.store.exportPosters),
  );

  List<({String id, IconData icon, String title, String subtitle, VoidCallback? onPressed})>
  _televisionEntries() => [
    (
      id: 'lan',
      icon: Icons.devices_rounded,
      title: '设备互联',
      subtitle: '局域网自动同步追剧与推送播放',
      onPressed: () => openLanSync(context),
    ),
    (
      id: 'web',
      icon: Icons.language_rounded,
      title: '局域网网页版',
      subtitle: '手机与电视用浏览器直接观看',
      onPressed: () => Navigator.push(
        context,
        MaterialPageRoute<void>(
          builder: (_) => WebServerScreen(
            repository: widget.repository,
            store: widget.store,
          ),
        ),
      ),
    ),
    (
      id: 'remote-download',
      icon: Icons.cloud_download_outlined,
      title: '下载到电脑',
      subtitle: '手机只下发任务，剧集存在电脑上',
      onPressed: () => Navigator.push(
        context,
        MaterialPageRoute<void>(
          builder: (_) => const RemoteDownloadScreen(),
        ),
      ),
    ),
    if (widget.repository.supportsSourceManagement)
      (
        id: 'sources',
        icon: Icons.dns_outlined,
        title: '站源管理',
        subtitle: '独立更新、连接与播放检测',
        onPressed: () => Navigator.push(
          context,
          MaterialPageRoute<void>(
            builder: (_) => SourcesScreen(
              repository: widget.repository,
              store: widget.store,
            ),
          ),
        ),
      ),
    (
      id: 'enhancement',
      icon: Icons.auto_awesome_outlined,
      title: '画质增强',
      subtitle: widget.store.playbackPreferences.enhancement.mode.label,
      onPressed: _chooseEnhancement,
    ),
    (
      id: 'theme',
      icon: Icons.palette_outlined,
      title: '外观主题',
      subtitle: AppTheme.label(widget.store.themeMode),
      onPressed: _chooseTheme,
    ),
    (
      id: 'profiles',
      icon: Icons.people_outline,
      title: '用户管理',
      subtitle: '当前：${widget.store.profile.name}',
      onPressed: () => Navigator.push(
        context,
        MaterialPageRoute<void>(
          builder: (_) => ProfilesScreen(store: widget.store),
        ),
      ),
    ),
    if (widget.store.canDownload)
      (
        id: 'download-preferences',
        icon: Icons.download_outlined,
        title: '下载偏好',
        subtitle: widget.store.downloadPreferences.qualityLabel,
        onPressed: () => Navigator.push(
          context,
          MaterialPageRoute<void>(
            builder: (_) => DownloadPreferencesScreen(store: widget.store),
          ),
        ),
      ),
    if (widget.store.canDownload)
      (
        id: 'storage',
        icon: Icons.folder_outlined,
        title: '下载目录与空间',
        subtitle: '查看存储用量、迁移已下载文件',
        onPressed: () => Navigator.push(
          context,
          MaterialPageRoute<void>(
            builder: (_) => StorageScreen(
              repository: widget.repository,
              store: widget.store,
            ),
          ),
        ),
      ),
    if (widget.store.profile.admin) ...[
      (
        id: 'resources',
        icon: Icons.settings_ethernet_rounded,
        title: '网络与资源',
        subtitle: '代理、目录请求间隔、下载并发与站源目录',
        onPressed: () => Navigator.push(
          context,
          MaterialPageRoute<void>(
            builder: (_) => ResourceSettingsScreen(
              repository: widget.repository,
              store: widget.store,
            ),
          ),
        ),
      ),
      (
        id: 'auto-export',
        icon: Icons.movie_filter_outlined,
        title: '自动导出 Emby',
        subtitle: widget.store.autoExport
            ? '已开启 · 在 exports 目录生成视频与海报元数据'
            : '已关闭 · 按确认开启',
        onPressed: _busy ? null : _toggleAutoExport,
      ),
      (
        id: 'export-posters',
        icon: Icons.image_outlined,
        title: '导出海报文件',
        subtitle: widget.store.exportPosters
            ? '已开启 · 同时写入海报文件'
            : '已关闭 · 只写海报 URL',
        onPressed: _busy ? null : _toggleExportPosters,
      ),
      (
        id: 'backup',
        icon: Icons.backup_outlined,
        title: '导出配置备份',
        subtitle: '包含本地用户、追剧、历史和设置，不含视频文件',
        onPressed: _busy ? null : () => _backup(false),
      ),
      (
        id: 'restore',
        icon: Icons.restore,
        title: '恢复配置备份',
        subtitle: '从备份文件恢复用户与设置',
        onPressed: _busy ? null : () => _backup(true),
      ),
    ],
  ];

  Widget _settingsHeader(BuildContext context) {
    final colors = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.fromLTRB(6, 8, 6, 22),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            'PREFERENCES',
            style: TextStyle(
              color: colors.secondary,
              fontSize: 10.5,
              fontWeight: FontWeight.w800,
              letterSpacing: 2.6,
            ),
          ),
          const SizedBox(height: 6),
          Text(
            '设置',
            style: TextStyle(
              color: colors.onSurface,
              fontSize: 28,
              fontWeight: FontWeight.w800,
              height: 1.15,
              letterSpacing: .4,
            ),
          ),
          const SizedBox(height: 8),
          Text(
            '外观、下载与站源设置只保存在当前设备；账号与播放能力由本机管理。',
            style: TextStyle(
              color: colors.onSurfaceVariant,
              fontSize: 12.5,
              height: 1.5,
            ),
          ),
        ],
      ),
    );
  }

  Widget _settingIcon(IconData icon) {
    final colors = Theme.of(context).colorScheme;
    return Container(
      width: 34,
      height: 34,
      decoration: BoxDecoration(
        color: colors.surfaceContainerHighest.withValues(alpha: .72),
        borderRadius: BorderRadius.circular(10),
      ),
      alignment: Alignment.center,
      child: Icon(icon, size: 18, color: colors.secondary),
    );
  }

  Widget _settingsSection(
    String label,
    IconData icon,
    List<Widget> children, {
    String? note,
  }) {
    final colors = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.only(bottom: 18),
      child: Container(
        decoration: BoxDecoration(
          color: colors.surfaceContainer,
          borderRadius: BorderRadius.circular(16),
          border: Border.all(
            color: colors.outlineVariant.withValues(alpha: .55),
            width: .6,
          ),
        ),
        clipBehavior: Clip.antiAlias,
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 14, 16, 11),
              child: Row(
                children: [
                  Icon(icon, size: 17, color: colors.secondary),
                  const SizedBox(width: 8),
                  Text(
                    label,
                    style: const TextStyle(
                      fontSize: 14.5,
                      fontWeight: FontWeight.w800,
                      letterSpacing: .3,
                    ),
                  ),
                  if (note != null) ...[
                    const Spacer(),
                    Text(
                      note,
                      style: TextStyle(
                        fontSize: 11,
                        color: colors.onSurfaceVariant,
                      ),
                    ),
                  ],
                ],
              ),
            ),
            Divider(
              height: 1,
              thickness: .5,
              color: colors.outlineVariant.withValues(alpha: .5),
            ),
            for (var i = 0; i < children.length; i++) ...[
              if (i > 0)
                Divider(
                  height: 1,
                  thickness: .5,
                  indent: 64,
                  endIndent: 14,
                  color: colors.outlineVariant.withValues(alpha: .4),
                ),
              children[i],
            ],
          ],
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) => AnimatedBuilder(
    animation: widget.store,
    builder: (_, _) => Scaffold(
      appBar: AppBar(toolbarHeight: 48, title: const SizedBox.shrink()),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 720),
          child: AppLayout.isTelevision(context)
              ? Builder(
                  builder: (_) {
                    final entries = _televisionEntries();
                    return RemoteList(
                      key: _listKey,
                      itemKeys: [for (final entry in entries) entry.id],
                      itemExtent: RemoteListTile.extent,
                      padding: const EdgeInsets.fromLTRB(12, 8, 12, 24),
                      autofocus: true,
                      itemBuilder: (_, index, node, onFocus) => RemoteListTile(
                        title: entries[index].title,
                        subtitle: entries[index].subtitle,
                        leading: Icon(entries[index].icon, size: 26),
                        focusNode: node,
                        onFocus: onFocus,
                        onPressed: entries[index].onPressed,
                      ),
                    );
                  },
                )
              : ListView(
                padding: const EdgeInsets.fromLTRB(16, 12, 16, 28),
                children: [
                  _settingsHeader(context),
                  _settingsSection(
                    '设备与互联',
                    Icons.devices_rounded,
                    [
                      ListTile(
                        key: const ValueKey('lan-settings'),
                        leading: _settingIcon(Icons.devices_rounded),
                      title: const Text('设备互联'),
                      subtitle: const Text('局域网自动同步追剧与推送播放'),
                      trailing: const Icon(Icons.chevron_right_rounded),
                      onTap: () => openLanSync(context),
                    ),
                    ListTile(
                      key: const ValueKey('web-settings'),
                      leading: _settingIcon(Icons.language_rounded),
                      title: const Text('局域网网页版'),
                      subtitle: const Text('手机与电视用浏览器直接观看'),
                      trailing: const Icon(Icons.chevron_right_rounded),
                      onTap: () => Navigator.push(
                        context,
                        MaterialPageRoute<void>(
                          builder: (_) => WebServerScreen(
                            repository: widget.repository,
                            store: widget.store,
                          ),
                        ),
                      ),
                    ),
                    ListTile(
                      key: const ValueKey('remote-download-setting'),
                      leading: _settingIcon(Icons.cloud_download_outlined),
                      title: const Text('下载到电脑'),
                      subtitle: const Text('手机只下发任务，剧集存在电脑上'),
                      trailing: const Icon(Icons.chevron_right_rounded),
                      onTap: () => Navigator.push(
                        context,
                        MaterialPageRoute<void>(
                          builder: (_) => const RemoteDownloadScreen(),
                        ),
                      ),
                    ),
                  ]),
                  if (widget.repository.supportsSourceManagement)
                    _settingsSection('内容与站源', Icons.dns_outlined, [
                      ListTile(
                        leading: _settingIcon(Icons.dns_outlined),
                        title: const Text('站源管理'),
                        subtitle: const Text('独立更新、连接与播放检测'),
                        trailing: const Icon(Icons.chevron_right_rounded),
                        onTap: () => Navigator.push(
                          context,
                          MaterialPageRoute<void>(
                            builder: (_) => SourcesScreen(
                              repository: widget.repository,
                              store: widget.store,
                            ),
                          ),
                        ),
                      ),
                      ListTile(
                        leading: _settingIcon(Icons.vpn_key_outlined),
                        title: const Text('桃果令牌'),
                        subtitle: Text(_taoguoHint),
                        enabled: !_tokenBusy,
                        trailing: const Icon(Icons.chevron_right_rounded),
                        onTap: _tokenBusy ? null : _editTaoguoToken,
                      ),
                    ]),
                  _settingsSection('外观与用户', Icons.palette_outlined, [
                    ListTile(
                      key: const ValueKey('theme-setting'),
                      leading: _settingIcon(Icons.palette_outlined),
                      title: const Text('外观主题'),
                      subtitle: Text(AppTheme.label(widget.store.themeMode)),
                      trailing: const Icon(Icons.chevron_right_rounded),
                      onTap: _chooseTheme,
                    ),
                    ListTile(
                      leading: _settingIcon(Icons.people_outline),
                      title: const Text('用户管理'),
                      subtitle: Text('当前：${widget.store.profile.name}'),
                      onTap: () => Navigator.push(
                        context,
                        MaterialPageRoute<void>(
                          builder: (_) => ProfilesScreen(store: widget.store),
                        ),
                      ),
                    ),
                  ]),
                  if (widget.store.canDownload)
                    _settingsSection('下载与存储', Icons.download_outlined, [
                      ListTile(
                        leading: _settingIcon(Icons.download_outlined),
                        title: const Text('下载偏好'),
                        subtitle: Text(
                          widget.store.downloadPreferences.qualityLabel,
                        ),
                        trailing: const Icon(Icons.chevron_right_rounded),
                        onTap: () => Navigator.push(
                          context,
                          MaterialPageRoute<void>(
                            builder: (_) => DownloadPreferencesScreen(
                              store: widget.store,
                            ),
                          ),
                        ),
                      ),
                      ListTile(
                        leading: _settingIcon(Icons.folder_outlined),
                        title: const Text('下载目录与空间'),
                        subtitle: const Text('查看存储用量、迁移已下载文件'),
                        onTap: () => Navigator.push(
                          context,
                          MaterialPageRoute<void>(
                            builder: (_) => StorageScreen(
                              repository: widget.repository,
                              store: widget.store,
                            ),
                          ),
                        ),
                      ),
                    ]),
                  if (widget.store.profile.admin)
                    _settingsSection('高级与备份', Icons.settings_ethernet_rounded, [
                      ListTile(
                        leading: _settingIcon(Icons.settings_ethernet_rounded),
                        title: const Text('网络与资源'),
                        subtitle: const Text('代理、目录请求间隔、下载并发与站源目录'),
                        trailing: const Icon(Icons.chevron_right_rounded),
                        onTap: () => Navigator.push(
                          context,
                          MaterialPageRoute<void>(
                            builder: (_) => ResourceSettingsScreen(
                              repository: widget.repository,
                              store: widget.store,
                            ),
                          ),
                        ),
                      ),
                      SwitchListTile(
                        value: widget.store.autoExport,
                        title: const Text('下载完成后自动导出 Emby'),
                        subtitle: const Text(
                          '在下载目录的 exports 中生成视频和海报 URL 元数据，可将该目录加入 Emby 媒体库。',
                        ),
                        onChanged: _busy
                            ? null
                            : (value) async {
                                try {
                                  if (value) {
                                    await BackgroundDownloads.ensureStarted();
                                  }
                                  await widget.store.setAutoExport(value);
                                } catch (error) {
                                  if (mounted) {
                                    setState(() => _message = error.toString());
                                  }
                                }
                              },
                      ),
                      SwitchListTile(
                        value: widget.store.exportPosters,
                        title: const Text('同时导出海报文件'),
                        subtitle: const Text('默认只写海报 URL。源站海报需要解密或外部读取失败时可开启。'),
                        onChanged: _busy
                            ? null
                            : (value) => saveUserChange(
                                context,
                                () => widget.store.setExportPosters(value),
                              ),
                      ),
                      ListTile(
                        leading: _settingIcon(Icons.backup_outlined),
                        title: const Text('导出配置备份'),
                        subtitle: const Text('包含本地用户、追剧、历史和设置，不含视频文件'),
                        onTap: _busy ? null : () => _backup(false),
                      ),
                      ListTile(
                        leading: _settingIcon(Icons.restore),
                        title: const Text('恢复配置备份'),
                        onTap: _busy ? null : () => _backup(true),
                      ),
                    ]),
                  if (Platform.isIOS)
                    const Padding(
                      padding: EdgeInsets.fromLTRB(6, 0, 6, 16),
                      child: Text('iOS 下载和媒体处理需要保持应用在前台；切到后台会暂停，回到前台后可继续。'),
                    ),
                  if (_busy) const LinearProgressIndicator(),
                  if (_message != null)
                    Padding(
                      padding: const EdgeInsets.all(16),
                      child: SelectableText(_message!),
                    ),
                  Padding(
                    padding: const EdgeInsets.only(top: 18, bottom: 8),
                    child: Text(
                      '红果鉴 v${AppLayout.versionOf(context)} · 设置仅保存在当前设备',
                      textAlign: TextAlign.center,
                      style: TextStyle(
                        fontSize: 11,
                        color: Theme.of(context).colorScheme.onSurfaceVariant,
                      ),
                    ),
                  ),
                ],
              ),
            ),
          ),
        ),
      );
}

class StorageScreen extends StatefulWidget {
  const StorageScreen({
    super.key,
    required this.repository,
    required this.store,
  });
  final AppRepository repository;
  final LocalStore store;
  @override
  State<StorageScreen> createState() => _StorageScreenState();
}

class _StorageScreenState extends State<StorageScreen> {
  Map<String, dynamic>? _info;
  String? _error;
  bool _busy = false;
  @override
  void initState() {
    super.initState();
    _refresh();
  }

  Future<void> _refresh() async {
    try {
      final info = await widget.repository.storage();
      if (mounted) {
        setState(() {
          _info = info;
          _error = null;
        });
      }
    } catch (error) {
      if (mounted) setState(() => _error = error.toString());
    }
  }

  Future<void> _move() async {
    String? parent;
    if (Platform.isAndroid || Platform.isIOS) {
      final support = await getApplicationSupportDirectory();
      final directories = <String, String>{support.path: '应用内部存储'};
      if (Platform.isAndroid) {
        final external = await getExternalStorageDirectories() ?? [];
        for (var i = 0; i < external.length; i++) {
          directories[external[i].path] = i == 0
              ? '设备共享存储（应用目录）'
              : 'SD 卡 ${i + 1}（应用目录）';
        }
      } else {
        final documents = await getApplicationDocumentsDirectory();
        directories[documents.path] = '文件 App 可见目录';
      }
      if (!mounted) return;
      parent = await showDialog<String>(
        context: context,
        builder: (context) => SimpleDialog(
          title: const Text('选择下载位置'),
          children: [
            for (final entry in directories.entries)
              SimpleDialogOption(
                onPressed: () => Navigator.pop(context, entry.key),
                child: Text(entry.value),
              ),
          ],
        ),
      );
    } else {
      parent = await FilePicker.getDirectoryPath(dialogTitle: '选择下载保存位置');
    }
    if (parent == null || !mounted) return;
    final yes = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('迁移已下载内容？'),
        content: Text(
          '将视频、合并成品及导出内容迁移到：\n$parent\n\n下载会先暂停，复制成功后清理旧目录。请保证目标有足够空间，并在完成后继续下载。',
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: const Text('迁移'),
          ),
        ],
      ),
    );
    if (yes != true || !mounted) return;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await widget.repository.moveDownloads(parent);
      await _refresh();
    } catch (error) {
      if (mounted) setState(() => _error = error.toString());
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) => PopScope(
    canPop: !_busy,
    child: Scaffold(
      appBar: AppBar(title: const Text('下载目录与空间')),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 720),
          child: ListView(
            padding: const EdgeInsets.all(20),
            children: [
              if (_info != null) ...[
                Text(
                  '已使用 ${storageSize((_info!['bytes'] as num?)?.toInt() ?? 0)}',
                  style: Theme.of(context).textTheme.headlineSmall,
                ),
                const SizedBox(height: 8),
                Text(
                  '剩余 ${storageSize((_info!['free'] as num?)?.toInt() ?? -1)} · ${_info!['files'] ?? 0} 个文件',
                ),
                const SizedBox(height: 24),
                const Text('当前下载目录'),
                const SizedBox(height: 8),
                SelectableText(_info!['directory'] as String? ?? ''),
                TextButton.icon(
                  onPressed: () => Clipboard.setData(
                    ClipboardData(text: _info!['directory'] as String? ?? ''),
                  ),
                  icon: const Icon(Icons.copy),
                  label: const Text('复制路径'),
                ),
                const SizedBox(height: 20),
                const Text('在下载页删除不需要的分集，在本地媒体页删除合并成品或 Emby 导出，可释放空间。'),
              ],
              if (_busy || (_info == null && _error == null))
                const Padding(
                  padding: EdgeInsets.symmetric(vertical: 20),
                  child: LinearProgressIndicator(),
                ),
              if (_busy) const Text('正在迁移，请保持应用运行…'),
              if (_error != null)
                Padding(
                  padding: const EdgeInsets.symmetric(vertical: 16),
                  child: Text(_error!),
                ),
              if (widget.store.profile.admin)
                FilledButton.icon(
                  onPressed: _busy ? null : _move,
                  icon: const Icon(Icons.drive_file_move_outline),
                  label: const Text('更改并迁移目录'),
                ),
              TextButton(
                onPressed: _busy ? null : _refresh,
                child: const Text('刷新用量'),
              ),
            ],
          ),
        ),
      ),
    ),
  );
}
