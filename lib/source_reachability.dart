import 'models.dart';
import 'source_status.dart' show sourceTime;

/// 源入口可达性结论（对应核心 app_source_reachability.go）。
///
/// 和 [SourceHealth] 的区别：[SourceHealth] 是「检测连接与播放」跑完的完整链路
/// 诊断，要几秒到几十秒；这里是后台轻量探活得出的入口状态，用来把死源标出来。
class SourceReachability {
  SourceReachability.fromJson(Map<String, dynamic> json)
    : source = json['source'] as String? ?? '',
      state = json['state'] as String? ?? 'unknown',
      failures = intValue(json['failures']),
      checkedAt = sourceTime(json['checkedAt']),
      host = json['host'] as String? ?? '',
      httpStatus = intValue(json['httpStatus']),
      latencyMs = intValue(json['latencyMs']),
      message = json['message'] as String? ?? '',
      pinned = json['pinned'] == true,
      usable = json['usable'] != false;

  final String source, state, host, message;
  final int failures, httpStatus, latencyMs;
  final DateTime? checkedAt;
  final bool pinned, usable;

  /// 只有"确认不可用"才需要提醒：未知状态还没探过，不该打扰用户。
  bool get unavailable => !usable;

  bool get blocked => state == 'blocked';

  String get label => switch (state) {
    'ok' => '入口正常',
    'blocked' => '入口被拦截',
    'down' => '入口不可达',
    _ => '未探测',
  };

  String get detail {
    if (message.isNotEmpty) return message;
    if (httpStatus > 0) return '$host · HTTP $httpStatus';
    return host;
  }
}

class SourceHealthReport {
  const SourceHealthReport({
    this.items = const [],
    this.refreshing = false,
    this.sweptAt,
  });

  SourceHealthReport.fromJson(Map<String, dynamic> json)
    : items = [
        for (final item in json['items'] as List? ?? [])
          SourceReachability.fromJson(Map<String, dynamic>.from(item as Map)),
      ],
      refreshing = json['refreshing'] == true,
      sweptAt = sourceTime(json['sweptAt']);

  final List<SourceReachability> items;
  final bool refreshing;
  final DateTime? sweptAt;

  static const empty = SourceHealthReport();

  SourceReachability? operator [](String source) {
    for (final item in items) {
      if (item.source == source) return item;
    }
    return null;
  }

  /// 一组源里是否全都没法用（用来给站源分组打警告）。
  bool groupUnusable(Iterable<String> sources) {
    var seen = false;
    for (final source in sources) {
      final item = this[source];
      if (item == null || !item.unavailable) return false;
      seen = true;
    }
    return seen;
  }

  List<String> get unusableSources => [
    for (final item in items)
      if (item.unavailable) item.source,
  ];
}
