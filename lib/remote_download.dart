import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:shared_preferences/shared_preferences.dart';

import 'core_bridge.dart';
import 'models.dart';

/// 手机端只当遥控器：下载交给同一局域网里的电脑，自己不留剧集。
///
/// 电脑端要打开「局域网网页版」（设置 → 局域网网页版 → 应用并启动），
/// 这里填它的访问地址和口令即可。
class RemoteDownloadSettings {
  static const _enabledKey = 'remote_download_enabled';
  static const _baseKey = 'remote_download_base';
  static const _tokenKey = 'remote_download_token';

  static Future<({bool enabled, String base, String token})> load() async {
    final prefs = await SharedPreferences.getInstance();
    return (
      enabled: prefs.getBool(_enabledKey) ?? false,
      base: _normalizeBase(prefs.getString(_baseKey) ?? ''),
      token: (prefs.getString(_tokenKey) ?? '').trim(),
    );
  }

  static Future<void> save({
    bool? enabled,
    String? base,
    String? token,
  }) async {
    final prefs = await SharedPreferences.getInstance();
    if (enabled != null) await prefs.setBool(_enabledKey, enabled);
    if (base != null) await prefs.setString(_baseKey, _normalizeBase(base));
    if (token != null) await prefs.setString(_tokenKey, token.trim());
  }

  /// 开关打开、且地址可用时才算就绪。
  static Future<bool> ready() async {
    final settings = await load();
    return settings.enabled && settings.base.isNotEmpty;
  }

  /// 用户常只填 `192.168.1.5:8977`，这里补全协议并去掉尾部斜杠。
  static String _normalizeBase(String value) {
    var text = value.trim();
    if (text.isEmpty) return '';
    if (!text.startsWith('http://') && !text.startsWith('https://')) {
      text = 'http://$text';
    }
    while (text.endsWith('/')) {
      text = text.substring(0, text.length - 1);
    }
    return text;
  }
}

class RemoteDownloadClient {
  static const _timeout = Duration(seconds: 25);

  static Future<Map<String, dynamic>> request(
    String path, {
    Map<String, dynamic>? body,
    Duration timeout = _timeout,
  }) async {
    final settings = await RemoteDownloadSettings.load();
    if (settings.base.isEmpty) {
      throw AppFailure('还没填电脑地址，请先在「下载到电脑」里配置');
    }
    final client = HttpClient()..connectionTimeout = timeout;
    try {
      final request = await client.openUrl(
        body == null ? 'GET' : 'POST',
        Uri.parse('${settings.base}$path'),
      );
      request.headers.set(HttpHeaders.contentTypeHeader, 'application/json');
      if (settings.token.isNotEmpty) {
        request.headers.set('X-Web-Token', settings.token);
      }
      if (body != null) request.add(utf8.encode(jsonEncode(body)));
      final response = await request.close().timeout(timeout);
      final text = await response.transform(utf8.decoder).join();
      Map<String, dynamic> payload = const {};
      if (text.trim().isNotEmpty) {
        final decoded = jsonDecode(text);
        if (decoded is Map<String, dynamic>) payload = decoded;
      }
      if (response.statusCode != 200 || payload['ok'] != true) {
        final message = (payload['error'] ?? text).toString().trim();
        throw AppFailure(
          message.isEmpty ? '电脑端返回 ${response.statusCode}' : message,
        );
      }
      final data = payload['data'];
      return data is Map ? data.cast<String, dynamic>() : const {};
    } on AppFailure {
      rethrow;
    } on TimeoutException {
      throw AppFailure('连接电脑超时，确认电脑开着「局域网网页版」且在同一 Wi-Fi');
    } on SocketException {
      throw AppFailure('连不上电脑，请检查地址和 Wi-Fi');
    } catch (error) {
      throw AppFailure('调用电脑失败：$error');
    } finally {
      client.close(force: true);
    }
  }

  /// 把要下载的分集交给电脑，返回电脑接受的任务数。
  static Future<int> enqueue(
    Drama drama,
    List<Episode> episodes, {
    int quality = 0,
  }) async {
    if (episodes.isEmpty) return 0;
    final data = await request(
      '/api/downloads',
      body: {
        'drama': drama.toJson(),
        'quality': quality,
        'entries': [
          for (final episode in episodes)
            {'chapter': episode.raw, 'index': episode.number},
        ],
      },
    );
    return (data['added'] as num?)?.toInt() ?? 0;
  }

  /// 电脑端当前的下载任务，用来在手机上查看进度。
  static Future<List<Map<String, dynamic>>> jobs() async {
    final data = await request('/api/downloads');
    final items = data['items'];
    if (items is! List) return const [];
    return [
      for (final item in items)
        if (item is Map) item.cast<String, dynamic>(),
    ];
  }

  /// 探活，配置页的「测试连接」用。
  static Future<void> ping() async {
    await request('/api/hello');
  }
}

/// 播放也交给电脑：手机只播放电脑转好的流，本机不落盘。
class RemotePlayback {
  /// 短超时探活，避免电脑不在线时让用户干等。
  static Future<bool> reachable() async {
    if (!await RemoteDownloadSettings.ready()) return false;
    try {
      await RemoteDownloadClient.request(
        '/api/hello',
        timeout: const Duration(seconds: 3),
      );
      return true;
    } catch (_) {
      return false;
    }
  }

  /// 让电脑准备这一集，并返回可直接播放的地址。
  static Future<PlaybackPlan> resolve(
    Drama drama,
    Episode episode, {
    int quality = 0,
  }) async {
    final input = <String, dynamic>{
      'drama': drama.toJson(),
      'chapter': episode.raw,
      'index': episode.number,
      'quality': quality,
    };
    var data = await RemoteDownloadClient.request('/api/media', body: input);
    final deadline = DateTime.now().add(const Duration(seconds: 110));
    while (data['mode'] == 'preparing') {
      if (DateTime.now().isAfter(deadline)) {
        throw AppFailure('电脑准备这一集超时了，稍后再试或换一集');
      }
      final jobId = data['jobId']?.toString() ?? '';
      if (jobId.isEmpty) break;
      await Future<void>.delayed(const Duration(milliseconds: 1200));
      final job = await RemoteDownloadClient.request('/api/job?id=$jobId');
      final state = job['state']?.toString() ?? '';
      if (state == 'failed') {
        final reason = job['error']?.toString() ?? '';
        throw AppFailure(reason.isEmpty ? '电脑下载这一集失败' : reason);
      }
      if (state != 'completed') continue;
      data = await RemoteDownloadClient.request('/api/media', body: input);
    }
    final path = data['url']?.toString() ?? '';
    if (path.isEmpty) throw AppFailure('电脑没能给出播放地址');
    final base = (await RemoteDownloadSettings.load()).base;
    return PlaybackPlan(
      url: path.startsWith('http') ? path : '$base$path',
      quality: (data['quality'] as num?)?.toInt() ?? quality,
      local: data['local'] == true,
    );
  }

  /// 开始播放时，顺手让电脑准备当前集和下一集。
  static Future<void> prefetch(
    Drama drama,
    List<Episode> chapters,
    int index, {
    int quality = 0,
  }) async {
    if (!await RemoteDownloadSettings.ready()) return;
    final targets = <Episode>[];
    if (index >= 0 && index < chapters.length) targets.add(chapters[index]);
    if (index + 1 >= 0 && index + 1 < chapters.length) {
      targets.add(chapters[index + 1]);
    }
    if (targets.isEmpty) return;
    try {
      await RemoteDownloadClient.enqueue(drama, targets, quality: quality);
    } catch (_) {
      // 预取失败不该影响正在播的这集
    }
  }
}
