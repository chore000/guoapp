import 'package:flutter/material.dart';

class AppBottomNavigation extends StatelessWidget {
  const AppBottomNavigation({
    super.key,
    required this.selectedIndex,
    required this.onDestinationSelected,
    required this.destinations,
  });

  final int selectedIndex;
  final ValueChanged<int> onDestinationSelected;
  final List<NavigationDestination> destinations;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    return Material(
      color: colors.surfaceContainerLow,
      child: SafeArea(
        top: false,
        child: DecoratedBox(
          decoration: BoxDecoration(
            border: Border(
              top: BorderSide(color: colors.outlineVariant, width: .6),
            ),
          ),
          child: Padding(
            padding: const EdgeInsets.fromLTRB(8, 7, 8, 5),
            child: Row(
              children: [
                for (final (index, destination) in destinations.indexed)
                  Expanded(
                    child: Semantics(
                      container: true,
                      button: true,
                      selected: index == selectedIndex,
                      child: Tooltip(
                        message: destination.label,
                        excludeFromSemantics: true,
                        child: InkWell(
                          key: ValueKey('bottom-nav-$index'),
                          borderRadius: BorderRadius.circular(16),
                          onTap: () => onDestinationSelected(index),
                          child: ConstrainedBox(
                            constraints: const BoxConstraints(
                              minHeight: 54,
                              minWidth: 48,
                            ),
                            child: Padding(
                              padding: const EdgeInsets.symmetric(
                                horizontal: 4,
                                vertical: 2,
                              ),
                              child: Column(
                                mainAxisSize: MainAxisSize.min,
                                mainAxisAlignment: MainAxisAlignment.center,
                                children: [
                                  AnimatedContainer(
                                    duration: const Duration(milliseconds: 180),
                                    curve: Curves.easeOut,
                                    padding: const EdgeInsets.symmetric(
                                      horizontal: 15,
                                      vertical: 5,
                                    ),
                                    decoration: BoxDecoration(
                                      color: index == selectedIndex
                                          ? colors.primary.withValues(
                                              alpha: .15,
                                            )
                                          : const Color(0x00000000),
                                      borderRadius: BorderRadius.circular(99),
                                    ),
                                    child: IconTheme(
                                      data: IconThemeData(
                                        size: 22,
                                        color: index == selectedIndex
                                            ? colors.primary
                                            : colors.onSurfaceVariant,
                                      ),
                                      child: index == selectedIndex
                                          ? destination.selectedIcon ??
                                                destination.icon
                                          : destination.icon,
                                    ),
                                  ),
                                  const SizedBox(height: 3),
                                  Text(
                                    destination.label,
                                    textAlign: TextAlign.center,
                                    maxLines: 1,
                                    overflow: TextOverflow.ellipsis,
                                    style: TextStyle(
                                      fontSize: 11.5,
                                      height: 1.2,
                                      fontWeight: index == selectedIndex
                                          ? FontWeight.w700
                                          : FontWeight.w500,
                                      color: index == selectedIndex
                                          ? colors.primary
                                          : colors.onSurfaceVariant,
                                    ),
                                  ),
                                ],
                              ),
                            ),
                          ),
                        ),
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
}
