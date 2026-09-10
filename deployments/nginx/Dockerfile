# =============================================================================
# Livento API Gateway - NGINX
# =============================================================================

FROM nginx:1.30.4-alpine3.24@sha256:97d490c12ba55b4946b01546d1c3ed324e8d41ab1c9fcb2a616aa470620e5b46

# Remove default configuration
RUN rm /etc/nginx/conf.d/default.conf

# Copy custom gateway configuration
COPY nginx.conf /etc/nginx/nginx.conf

# Prepare only the runtime paths that the non-root worker must write.
RUN mkdir -p \
      /tmp \
      /var/cache/nginx/client_temp \
      /var/cache/nginx/proxy_temp \
      /var/cache/nginx/fastcgi_temp \
      /var/cache/nginx/uwsgi_temp \
      /var/cache/nginx/scgi_temp \
      /var/log/nginx \
    && chown -R nginx:nginx /tmp /var/cache/nginx /var/log/nginx

EXPOSE 8080

USER nginx

CMD ["nginx", "-g", "daemon off;"]
